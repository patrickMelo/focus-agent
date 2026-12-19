package main

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Fetched pages and search results are kept in memory for a while, so that
// the model reading on with an offset, repeating a search, or a subagent
// fetching what the main conversation already did, does not ask the site
// again. Nothing is written to disk: the cache ends with Focus.

const (
	// A page is kept at least this long, also when its headers say it must
	// not be cached: the cache only spares the site a request the model
	// repeats within minutes.
	defaultCacheLifetime = 10 * time.Minute
	maxCacheLifetime     = 24 * time.Hour

	defaultCacheMegabytes = 100
	maxCacheMegabytes     = 4096

	// The longest wait a 429 answer is remembered for.
	maxRetryAfter = time.Hour
)

type cacheEntry struct {
	page      fetchedPage    // for fetch
	results   []SearchResult // for search: formatted when read, so a new limit applies at once
	size      int
	storedAt  time.Time
	expiresAt time.Time
}

type webCache struct {
	mutex     sync.Mutex
	entries   map[string]*cacheEntry
	usedBytes int
	capBytes  int

	// Hosts that answered 429, and until when they asked to be left alone.
	blockedUntil map[string]time.Time

	now func() time.Time // replaced in tests
}

func newWebCache(capBytes int) *webCache {
	return &webCache{entries: map[string]*cacheEntry{}, blockedUntil: map[string]time.Time{}, capBytes: capBytes, now: time.Now}
}

var pageCache = newWebCache(defaultCacheMegabytes * 1024 * 1024)

// SetCapacity changes the memory cap; zero turns the cache off.
func (cache *webCache) SetCapacity(capBytes int) {
	cache.mutex.Lock()
	defer cache.mutex.Unlock()

	cache.capBytes = capBytes
	cache.evict(0)
}

// get returns a live entry and how old it is.
func (cache *webCache) get(key string) (*cacheEntry, time.Duration, bool) {
	cache.mutex.Lock()
	defer cache.mutex.Unlock()

	entry, found := cache.entries[key]

	if !found {
		return nil, 0, false
	}

	now := cache.now()

	if !now.Before(entry.expiresAt) {
		cache.remove(key)
		return nil, 0, false
	}

	return entry, now.Sub(entry.storedAt), true
}

func (cache *webCache) put(key string, entry cacheEntry, lifetime time.Duration) {
	cache.mutex.Lock()
	defer cache.mutex.Unlock()

	entry.size = len(key) + len(entry.page.title)

	for _, line := range entry.page.lines {
		entry.size += len(line) + 16 // the string header
	}

	for _, result := range entry.results {
		entry.size += len(result.Title) + len(result.Address) + len(result.Snippet) + 48
	}

	if entry.size > cache.capBytes {
		return
	}

	cache.remove(key)
	cache.evict(entry.size)

	entry.storedAt = cache.now()
	entry.expiresAt = entry.storedAt.Add(lifetime)
	cache.entries[key] = &entry
	cache.usedBytes += entry.size
}

func (cache *webCache) remove(key string) {
	if entry, found := cache.entries[key]; found {
		cache.usedBytes -= entry.size
		delete(cache.entries, key)
	}
}

// evict drops expired entries, then the oldest, until room bytes more fit
// under the cap.
func (cache *webCache) evict(room int) {
	now := cache.now()

	for key, entry := range cache.entries {
		if !now.Before(entry.expiresAt) {
			cache.remove(key)
		}
	}

	for cache.usedBytes+room > cache.capBytes && len(cache.entries) > 0 {
		oldestKey := ""

		for key, entry := range cache.entries {
			if oldestKey == "" || entry.storedAt.Before(cache.entries[oldestKey].storedAt) {
				oldestKey = key
			}
		}

		cache.remove(oldestKey)
	}
}

// block remembers that host asked to be left alone for wait.
func (cache *webCache) block(host string, wait time.Duration) {
	cache.mutex.Lock()
	defer cache.mutex.Unlock()

	now := cache.now()

	// Waits that are over go here, so the map holds only running ones.
	for blockedHost, until := range cache.blockedUntil {
		if !now.Before(until) {
			delete(cache.blockedUntil, blockedHost)
		}
	}

	cache.blockedUntil[strings.ToLower(host)] = now.Add(wait)
}

// blockedFor says how much longer host asked to be left alone.
func (cache *webCache) blockedFor(host string) time.Duration {
	cache.mutex.Lock()
	defer cache.mutex.Unlock()

	host = strings.ToLower(host)
	remaining := cache.blockedUntil[host].Sub(cache.now())

	if remaining <= 0 {
		delete(cache.blockedUntil, host)
		return 0
	}

	return remaining
}

// cacheKey is the address without its fragment, which the server never sees.
func cacheKey(address string) string {
	parsed, err := url.Parse(address)

	if err != nil {
		return address
	}

	parsed.Fragment = ""

	return parsed.String()
}

// cacheLifetime reads how long the response may be kept: max-age, or
// Expires against Date, less the Age it already had. A lifetime shorter
// than the default, or none, or no-store and no-cache, give the default.
func cacheLifetime(header http.Header) time.Duration {
	lifetime := time.Duration(0)
	hasMaxAge := false

	for _, directive := range strings.Split(header.Get("Cache-Control"), ",") {
		name, value, _ := strings.Cut(strings.TrimSpace(strings.ToLower(directive)), "=")

		switch name {
		case "no-store", "no-cache":
			return defaultCacheLifetime

		case "max-age":
			if seconds, err := strconv.Atoi(strings.Trim(value, `"`)); err == nil {
				lifetime = time.Duration(seconds) * time.Second
				hasMaxAge = true
			}
		}
	}

	if !hasMaxAge {
		expires, expiresErr := http.ParseTime(header.Get("Expires"))
		date, dateErr := http.ParseTime(header.Get("Date"))

		if expiresErr == nil && dateErr == nil {
			lifetime = expires.Sub(date)
		}
	}

	if age, err := strconv.Atoi(header.Get("Age")); err == nil {
		lifetime -= time.Duration(age) * time.Second
	}

	return min(max(lifetime, defaultCacheLifetime), maxCacheLifetime)
}

// rateLimitWait tells whether a response says the client asked too often,
// and how long to wait: a 429, or a 403 that says so the way GitHub's API
// does, with X-RateLimit-Remaining at 0 or a Retry-After. Such a 403 is
// not a refusal of the client, so asking again under another name would
// only spend a request.
func rateLimitWait(response *http.Response, now time.Time) (time.Duration, bool) {
	header := response.Header
	isLimited := response.StatusCode == http.StatusTooManyRequests ||
		response.StatusCode == http.StatusForbidden && (strings.TrimSpace(header.Get("X-RateLimit-Remaining")) == "0" || header.Get("Retry-After") != "")

	if !isLimited {
		return 0, false
	}

	wait := retryAfter(header, now)

	// X-RateLimit-Reset is the moment the limit starts afresh, in Unix
	// seconds.
	if wait <= 0 {
		if reset, err := strconv.ParseInt(strings.TrimSpace(header.Get("X-RateLimit-Reset")), 10, 64); err == nil {
			wait = time.Unix(reset, 0).Sub(now)
		}
	}

	// With neither, a few minutes is a fair guess.
	if wait <= 0 {
		wait = 5 * time.Minute
	}

	return wait, true
}

// retryAfter reads Retry-After, in seconds or as a date; zero without one.
func retryAfter(header http.Header, now time.Time) time.Duration {
	value := strings.TrimSpace(header.Get("Retry-After"))

	if seconds, err := strconv.Atoi(value); err == nil {
		return time.Duration(seconds) * time.Second
	}

	if date, err := http.ParseTime(value); err == nil {
		return date.Sub(now)
	}

	return 0
}

// describeAge says how old a cached copy or a session is.
func describeAge(age time.Duration) string {
	minutes := int(age.Minutes())

	switch {
	case minutes < 1:
		return "less than a minute ago"
	case minutes == 1:
		return "1 minute ago"
	case minutes < 120:
		return fmt.Sprintf("%d minutes ago", minutes)
	case minutes >= 48*60:
		return fmt.Sprintf("%d days ago", minutes/(24*60))
	default:
		return fmt.Sprintf("%d hours ago", minutes/60)
	}
}
