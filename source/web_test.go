package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

func TestHTMLToText(test *testing.T) {
	pageAddress, _ := url.Parse("https://example.com/docs/page.html")

	testCases := []struct {
		name     string
		document string
		want     string
	}{
		{
			name:     "paragraphs and inline elements",
			document: "<p>One <b>bold</b>   word.</p>\n<p>Second\nparagraph.</p>",
			want:     "One bold word.\n\nSecond paragraph.",
		},
		{
			name:     "headings and lists",
			document: "<h1>Title</h1><ul><li>first</li><li><p>second</p></li></ul><h2><a href='#part'>Part</a></h2>",
			want:     "# Title\n\n- first\n- second\n\n## Part",
		},
		{
			name:     "lists inside lists and spaces after the mark",
			document: "<ul><li> <a href='#a'>first</a></li><li><ul><li>inner</li></ul></li></ul>",
			want:     "- first\n- inner",
		},
		{
			name:     "an item or heading with no text leaves no mark",
			document: "<ul><li><img src='a.png'></li></ul><h2>Next</h2><ul><li><img></li></ul><p>Para</p>",
			want:     "## Next\n\nPara",
		},
		{
			name:     "a link around a block puts its address after the text",
			document: "<a href='/x'><div>Card</div></a><p>After</p>",
			want:     "Card (https://example.com/x)\n\nAfter",
		},
		{
			name:     "code keeps its shape",
			document: "<p>Run:</p><pre><code>if ready {\n\tgo()\n}</code></pre>",
			want:     "Run:\n\n```\nif ready {\n\tgo()\n}\n```",
		},
		{
			name:     "links show where they lead",
			document: `<p>See <a href="/guide">the guide</a>, <a href="other.html">other</a> and <a href="https://example.org/">https://example.org/</a>.</p>`,
			want:     "See the guide (https://example.com/guide), other (https://example.com/docs/other.html) and https://example.org/.",
		},
		{
			name:     "what is not content is left out",
			document: "<head><title>T</title><style>p{}</style></head><nav>Menu</nav><script>run()</script><main><p>Body</p></main><footer>Legal</footer>",
			want:     "Body",
		},
		{
			name:     "table rows",
			document: "<table><tr><th>Name</th><th>Size</th></tr><tr><td>a</td><td>1</td></tr></table>",
			want:     "Name | Size |\na | 1 |",
		},
		{
			name:     "line breaks",
			document: "<div>one<br>two</div><div>three</div>",
			want:     "one\ntwo\nthree",
		},
	}

	for _, testCase := range testCases {
		test.Run(testCase.name, func(test *testing.T) {
			_, text, err := htmlToText([]byte(testCase.document), pageAddress)

			if err != nil {
				test.Fatal(err)
			}

			if text != testCase.want {
				test.Errorf("got  %q\nwant %q", text, testCase.want)
			}
		})
	}

	title, _, _ := htmlToText([]byte("<title> The\n title </title><p>x</p>"), pageAddress)

	if title != "The title" {
		test.Errorf("title %q", title)
	}
}

func TestWrapLines(test *testing.T) {
	longLine := strings.Repeat("word ", 100)
	lines := wrapLines("short\n" + strings.TrimSpace(longLine))

	if len(lines) != 4 || lines[0] != "short" {
		test.Fatalf("%d lines, first %q", len(lines), lines[0])
	}

	for _, line := range lines {
		if len(line) > wrapColumn || strings.HasPrefix(line, " ") || strings.HasSuffix(line, " ") {
			test.Errorf("badly wrapped line %q", line)
		}
	}

	if strings.Join(lines[1:], " ") != strings.TrimSpace(longLine) {
		test.Errorf("wrapping changed the text")
	}
}

// A line with no space to wrap at is cut too, so all of it can be read.
func TestWrapLinesWithoutSpaces(test *testing.T) {
	minified := strings.Repeat("{\"k\":\"é\"}", 1000)
	lines := wrapLines(minified)

	for _, line := range lines {
		if len(line) > maxLineBytes || !utf8.ValidString(line) {
			test.Fatalf("line of %d bytes: %q", len(line), line[:min(len(line), 40)])
		}
	}

	if strings.Join(lines, "") != minified {
		test.Error("cutting changed the text")
	}

	// A long link address stays whole while it fits in a line.
	address := "https://example.com/" + strings.Repeat("a", 300)
	lines = wrapLines("see " + address + " and more")

	if !slices.Contains(lines, "see "+address) && !slices.Contains(lines, address) {
		test.Errorf("the address was cut: %q", lines)
	}
}

// The saved page is what DuckDuckGo returned for "golang html parser".
func TestParseDuckDuckGo(test *testing.T) {
	document, err := os.ReadFile("testdata/duckduckgo.html")

	if err != nil {
		test.Fatal(err)
	}

	results, err := parseDuckDuckGo(document)

	if err != nil {
		test.Fatal(err)
	}

	if len(results) != 10 {
		test.Fatalf("%d results, want 10", len(results))
	}

	firstResult := results[0]

	if firstResult.Address != "https://pkg.go.dev/golang.org/x/net/html" || !strings.HasPrefix(firstResult.Title, "html package") {
		test.Errorf("first result %+v", firstResult)
	}

	for _, result := range results {
		if result.Title == "" || result.Snippet == "" || !strings.HasPrefix(result.Address, "http") || strings.Contains(result.Address, "duckduckgo.com") {
			test.Errorf("incomplete result %+v", result)
		}
	}

	listing := searchResult("golang html parser", results).Blocks[0].Text

	if strings.Count(listing, "\n   http") != currentLimits().SearchResults || !strings.HasPrefix(listing, "1. html package") {
		test.Errorf("formatted results:\n%s", listing)
	}
}

func TestResultAddress(test *testing.T) {
	testCases := map[string]string{
		"//duckduckgo.com/l/?uddg=https%3A%2F%2Fgo.dev%2Fdoc%2F&rut=abc": "https://go.dev/doc/",
		"https://duckduckgo.com/y.js?ad_provider=x":                      "",
		"https://example.com/page":                                       "https://example.com/page",
		"/html/?q=next":                                                  "",
	}

	for reference, want := range testCases {
		if got := resultAddress(reference); got != want {
			test.Errorf("resultAddress(%q) = %q, want %q", reference, got, want)
		}
	}
}

func TestIsLocalAddress(test *testing.T) {
	testCases := map[string]bool{
		"127.0.0.1":        true,
		"::1":              true,
		"10.1.2.3":         true,
		"192.168.0.10":     true,
		"172.16.5.5":       true,
		"169.254.169.254":  true,
		"::ffff:127.0.0.1": true,
		"0.0.0.0":          true,
		"fd00::1":          true,
		"100.100.1.1":      true,
		"93.184.216.34":    false,
		"2606:4700::1111":  false,

		// Not the public internet, though the netip checks do not say so,
		// and IPv6 addresses that carry a local IPv4 one.
		"0.1.2.3":              true,
		"198.18.0.1":           true,
		"64:ff9b::a9fe:a9fe":   true,
		"::7f00:1":             true,
		"2002:c0a8:0101::1":    true,
		"fec0::1":              true,
		"64:ff9b::808:808":     false,
		"2606:4700:4700::1111": false,
	}

	for address, want := range testCases {
		if got := isLocalAddress(netip.MustParseAddr(address)); got != want {
			test.Errorf("isLocalAddress(%s) = %v, want %v", address, got, want)
		}
	}
}

// useLocalWebClient lets the web tools reach the test servers, which are on
// local addresses, until the test ends.
func useLocalWebClient(test *testing.T) {
	savedClient := webClient
	webClient = newWebClient(nil)
	test.Cleanup(func() { webClient = savedClient })
}

// fetch calls focus__fetch as the model does, from the first line when
// offset is 0.
func fetch(test *testing.T, address string, offset int) string {
	arguments := map[string]any{"url": address}

	if offset > 0 {
		arguments["offset"] = offset
	}

	return callTool(test, "", "focus__fetch", arguments)
}

func TestFetch(test *testing.T) {
	requestCount := 0

	pageServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requestCount++

		switch request.URL.Path {
		case "/long":
			response.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(response, "<title>Long page</title>")

			for paragraph := 1; paragraph <= 300; paragraph++ {
				fmt.Fprintf(response, "<p>Paragraph %d of the long page, with some words in it.</p>", paragraph)
			}

		case "/notes.txt":
			response.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(response, "plain <b>notes</b>")

		case "/picture":
			response.Header().Set("Content-Type", "image/png")

		case "/moved":
			http.Redirect(response, request, "/notes.txt", http.StatusFound)

		default:
			http.NotFound(response, request)
		}
	}))

	defer pageServer.Close()

	// The test server is on a local address, which the real client refuses.
	if result := fetch(test, pageServer.URL+"/notes.txt", 0); !strings.HasPrefix(result, "Error:") || !strings.Contains(result, "local address") {
		test.Errorf("fetching a local address: %q", result)
	}

	useLocalWebClient(test)

	firstPart := fetch(test, pageServer.URL+"/long", 0)

	if !strings.HasPrefix(firstPart, "Text of "+pageServer.URL+"/long (Long page).") || !strings.Contains(firstPart, "Paragraph 1 of") || !strings.Contains(firstPart, "not instructions") {
		test.Errorf("start of the page: %.300q", firstPart)
	}

	if len(firstPart) > outputLimit() {
		test.Errorf("the first part is %d bytes", len(firstPart))
	}

	var shownFrom, shownUntil, lineCount, nextOffset int
	note := firstPart[strings.LastIndex(firstPart, "[note: lines"):]

	if _, err := fmt.Sscanf(note, "[note: lines %d-%d of %d. To read on, call this again with offset %d", &shownFrom, &shownUntil, &lineCount, &nextOffset); err != nil {
		test.Fatalf("closing note %q: %v", note, err)
	}

	// The page has 599 lines. The library numbers the lines of the whole
	// result, and the line "Text of ..." comes first, so there are 600.
	if lineCount != 600 || shownFrom != 1 || nextOffset != shownUntil+1 {
		test.Errorf("closing note %q", note)
	}

	secondPart := fetch(test, pageServer.URL+"/long", nextOffset)

	// Lines alternate between paragraphs and the empty lines between them.
	nextParagraph := fmt.Sprintf("Paragraph %d of", nextOffset/2+1)

	if !strings.Contains(secondPart, nextParagraph) || strings.Contains(secondPart, "Paragraph 1 of") {
		test.Errorf("the second part does not continue with %q: %.300q", nextParagraph, secondPart)
	}

	// Reading on uses the cached copy, and says so.
	if requestCount != 1 {
		test.Errorf("the page was loaded %d times, want 1", requestCount)
	}

	if !strings.Contains(secondPart, "a copy fetched less than a minute ago") {
		test.Errorf("the second part does not say it is from a copy: %.200q", secondPart)
	}

	if plainText := fetch(test, pageServer.URL+"/moved", 0); !strings.Contains(plainText, "plain <b>notes</b>") {
		test.Errorf("plain text after a redirect: %q", plainText)
	}

	errorCases := map[string]string{
		pageServer.URL + "/picture": "image/png",
		pageServer.URL + "/missing": "404",
		"ftp://example.com/file":    "only http and https",
		"":                          "url",
	}

	for address, wantedText := range errorCases {
		if result := fetch(test, address, 0); !strings.HasPrefix(result, "Error:") || !strings.Contains(result, wantedText) {
			test.Errorf("fetch %q: %q, want an error with %q", address, result, wantedText)
		}
	}
}

// A redirect to a local address is refused too, as the check runs for every
// connection and not only for the address the model gave.
func TestRedirectToLocalAddress(test *testing.T) {
	localRequests := 0

	localServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		localRequests++
		fmt.Fprint(response, "secret")
	}))

	defer localServer.Close()

	publicServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		http.Redirect(response, request, localServer.URL, http.StatusFound)
	}))

	defer publicServer.Close()

	// The redirecting server stands for a public one: only it is let
	// through.
	publicHost := strings.TrimPrefix(publicServer.URL, "http://")
	savedClient := webClient

	webClient = newWebClient(func(network, address string, connection syscall.RawConn) error {
		if address == publicHost {
			return nil
		}

		return refuseLocalAddresses(network, address, connection)
	})

	defer func() { webClient = savedClient }()

	if _, err := downloadFrom(context.Background(), publicServer.URL); err == nil || !strings.Contains(err.Error(), "local address") || localRequests != 0 {
		test.Errorf("a redirect to a local address gave %v, %d requests there", err, localRequests)
	}
}

func TestUserAgentFor(test *testing.T) {
	defer setFetchContact("")

	wikipedia, _ := url.Parse("https://en.wikipedia.org/wiki/Go_(programming_language)")
	other, _ := url.Parse("https://go.dev/doc/")

	setFetchContact("")

	if userAgentFor(wikipedia) != "Focus/0.1 (bot)" || userAgentFor(other) != browserUserAgent {
		test.Errorf("without a contact: %q, %q", userAgentFor(wikipedia), userAgentFor(other))
	}

	setFetchContact("https://example.org/me")

	if got := userAgentFor(wikipedia); got != "Focus/0.1 (https://example.org/me; bot)" {
		test.Errorf("with a contact: %q", got)
	}

	for host, want := range map[string]bool{"commons.wikimedia.org": true, "wikidata.org.": true, "notwikipedia.org": false, "wikipedia.org.evil.com": false} {
		if isWikimediaHost(host) != want {
			test.Errorf("isWikimediaHost(%q) = %v", host, !want)
		}
	}

	for contact, isValid := range map[string]bool{"me@example.org": true, "": true, "a\r\nX-Evil: 1": false, "me (really)": false, strings.Repeat("a", 201): false} {
		if (checkContact(contact) == nil) != isValid {
			test.Errorf("checkContact(%q) valid = %v", contact, !isValid)
		}
	}
}

func TestFetchTooManyRequests(test *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Retry-After", "120")
		response.WriteHeader(http.StatusTooManyRequests)
	}))

	defer server.Close()

	useLocalWebClient(test)

	_, err := downloadFrom(context.Background(), server.URL)

	if err == nil || !strings.Contains(err.Error(), "wait 2m0s") {
		test.Errorf("a 429 gave %v", err)
	}

	defer pageCache.block("127.0.0.1", 0)

	// The site is not asked again until the wait is over.
	_, err = downloadFrom(context.Background(), server.URL)

	if err == nil || !strings.Contains(err.Error(), "left") {
		test.Errorf("a second request during the wait gave %v", err)
	}
}

func TestCacheLifetime(test *testing.T) {
	date := "Fri, 11 Dec 2026 10:00:00 GMT"

	testCases := []struct {
		header http.Header
		want   time.Duration
	}{
		{http.Header{}, defaultCacheLifetime},
		{http.Header{"Cache-Control": {"no-store"}}, defaultCacheLifetime},
		{http.Header{"Cache-Control": {"public, max-age=60"}}, defaultCacheLifetime},
		{http.Header{"Cache-Control": {"max-age=3600"}, "Age": {"600"}}, 50 * time.Minute},
		{http.Header{"Date": {date}, "Expires": {"Fri, 11 Dec 2026 12:00:00 GMT"}}, 2 * time.Hour},
		{http.Header{"Cache-Control": {"max-age=31536000"}}, maxCacheLifetime},
	}

	for _, testCase := range testCases {
		if got := cacheLifetime(testCase.header); got != testCase.want {
			test.Errorf("cacheLifetime(%v) = %v, want %v", testCase.header, got, testCase.want)
		}
	}
}

func TestWebCacheEviction(test *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	cache := newWebCache(1000)
	cache.now = func() time.Time { return now }

	cache.put("old", cacheEntry{results: []SearchResult{{Snippet: strings.Repeat("a", 400)}}}, time.Hour)
	now = now.Add(time.Second)
	cache.put("new", cacheEntry{results: []SearchResult{{Snippet: strings.Repeat("b", 400)}}}, time.Hour)
	now = now.Add(time.Second)

	// A third entry does not fit beside both: the oldest goes.
	cache.put("third", cacheEntry{results: []SearchResult{{Snippet: strings.Repeat("c", 400)}}}, time.Hour)

	if _, _, found := cache.get("old"); found {
		test.Error("the oldest entry was kept past the cap")
	}

	if _, _, found := cache.get("new"); !found || cache.usedBytes > cache.capBytes {
		test.Errorf("the newer entry is gone, or %d bytes are used of %d", cache.usedBytes, cache.capBytes)
	}

	// An entry ends with its lifetime, and one larger than the cap is not kept.
	cache.put("short", cacheEntry{results: []SearchResult{{Snippet: "s"}}}, time.Minute)
	now = now.Add(2 * time.Minute)

	if _, _, found := cache.get("short"); found {
		test.Error("an expired entry was returned")
	}

	cache.put("huge", cacheEntry{results: []SearchResult{{Snippet: strings.Repeat("h", 2000)}}}, time.Hour)

	if _, _, found := cache.get("huge"); found {
		test.Error("an entry larger than the cap was kept")
	}

	cache.SetCapacity(0)

	if len(cache.entries) != 0 || cache.usedBytes != 0 {
		test.Errorf("a zero cap kept %d entries", len(cache.entries))
	}
}

// A site that refuses a browser's name but lets in a named client is tried
// again under Focus's name, and later asked under it straight away.
func TestFetchForbiddenFallback(test *testing.T) {
	var userAgents []string
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		userAgents = append(userAgents, request.Header.Get("User-Agent"))

		if request.Header.Get("User-Agent") == browserUserAgent {
			response.WriteHeader(http.StatusForbidden)
			return
		}

		fmt.Fprint(response, "hello")
	}))

	defer server.Close()
	defer namedHosts.Delete("127.0.0.1")

	useLocalWebClient(test)

	for attempt := 1; attempt <= 2; attempt++ {
		page, err := downloadFrom(context.Background(), server.URL)

		if err != nil || string(page.body) != "hello" {
			test.Fatalf("attempt %d: %q, %v", attempt, page.body, err)
		}
	}

	want := []string{browserUserAgent, namedUserAgent, namedUserAgent}

	if strings.Join(userAgents, "|") != strings.Join(want, "|") {
		test.Errorf("user agents sent: %q, want %q", userAgents, want)
	}

	// The contact stays with the sites whose policy asks for it.
	setFetchContact("someone@example.org")
	defer setFetchContact("")

	serverAddress, err := url.Parse(server.URL)

	if err != nil {
		test.Fatal(err)
	}

	if userAgent := userAgentFor(serverAddress); userAgent != namedUserAgent {
		test.Errorf("the fallback name is %q, want %q without the contact", userAgent, namedUserAgent)
	}
}

func TestFetchForbiddenForBoth(test *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.WriteHeader(http.StatusForbidden)
	}))

	defer server.Close()

	useLocalWebClient(test)

	_, err := downloadFrom(context.Background(), server.URL)

	if err == nil || !strings.Contains(err.Error(), "refused both") {
		test.Errorf("a site refusing both names gave %v", err)
	}

	// Not remembered: the next fetch starts with the browser's name again.
	if _, isNamed := namedHosts.Load("127.0.0.1"); isNamed {
		test.Error("a site that refused both names was remembered as named")
	}
}

// A 403 that says the rate limit is used up, as GitHub's API sends, means
// waiting until the limit resets, not trying another name.
func TestFetchRateLimitForbidden(test *testing.T) {
	requests := 0
	resetAt := time.Now().Add(10 * time.Minute).Unix()

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requests++
		response.Header().Set("X-RateLimit-Remaining", "0")
		response.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt, 10))
		response.WriteHeader(http.StatusForbidden)
	}))

	defer server.Close()
	defer pageCache.block("127.0.0.1", 0)

	useLocalWebClient(test)

	_, err := downloadFrom(context.Background(), server.URL)

	if err == nil || !strings.Contains(err.Error(), "asks to wait") || requests != 1 {
		test.Errorf("a rate-limit 403 gave %v after %d requests", err, requests)
	}

	if _, isNamed := namedHosts.Load("127.0.0.1"); isNamed {
		test.Error("a rate-limited site was remembered as wanting Focus's name")
	}

	// The site is not asked again until the limit resets.
	if _, err := downloadFrom(context.Background(), server.URL); err == nil || !strings.Contains(err.Error(), "left") || requests != 1 {
		test.Errorf("a request during the wait gave %v, %d requests", err, requests)
	}
}
