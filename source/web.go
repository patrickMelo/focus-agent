package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"

	tools "github.com/patrickMelo/focus-tools/package"
)

// searchAddress is the search engine's page without JavaScript; a test
// points it at a server of its own.
var searchAddress = "https://html.duckduckgo.com/html/"

const (
	webTimeout   = 20 * time.Second
	maxPageBytes = 2 * 1024 * 1024
	maxRedirects = 5
	wrapColumn   = 200

	// Search engines and many sites refuse a client they do not know, so
	// requests are sent under a browser's name.
	browserUserAgent = "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0"

	// Wikimedia blocks automated clients that use a browser's name, and asks
	// them for their own, with contact details, and "bot":
	// https://foundation.wikimedia.org/wiki/Policy:Wikimedia_Foundation_User-Agent_Policy
	focusUserAgent = "Focus/0.1"

	maxContactLength = 200
)

// wikimediaDomains are the sites the Wikimedia User-Agent policy covers.
var wikimediaDomains = []string{
	"wikipedia.org", "wikimedia.org", "wiktionary.org", "wikidata.org", "wikibooks.org",
	"wikinews.org", "wikiquote.org", "wikisource.org", "wikiversity.org", "wikivoyage.org",
	"mediawiki.org", "wikifunctions.org",
}

// fetchContact is the developer's contact for sites that ask clients to
// name themselves: the fetch.contact setting. Empty without one.
var fetchContact atomic.Pointer[string]

func setFetchContact(contact string) {
	fetchContact.Store(&contact)
}

// checkContact refuses what cannot go into a header, or would break the
// parenthesis it is placed in.
func checkContact(contact string) error {
	if len(contact) > maxContactLength {
		return fmt.Errorf("the contact is longer than %d characters", maxContactLength)
	}

	for _, character := range contact {
		if character < ' ' || character > '~' || character == '(' || character == ')' {
			return errors.New("the contact may only hold printable ASCII without parentheses, such as an address or a URL")
		}
	}

	return nil
}

func isWikimediaHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))

	for _, domain := range wikimediaDomains {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}

	return false
}

// namedHosts are the sites that refused a browser's name but let Focus in
// under its own, for as long as Focus runs, so the next fetch from them
// goes straight to the name that works.
var namedHosts sync.Map

// namedUserAgent is Focus's own name for sites other than Wikimedia's. It
// leaves out the contact, which only the sites whose policy asks for it get.
const namedUserAgent = focusUserAgent + " (bot)"

// userAgentFor names Focus to the sites that ask for it, and a browser to
// the rest, which often refuse a client they do not know.
func userAgentFor(address *url.URL) string {
	if !isWikimediaHost(address.Hostname()) {
		if _, isNamed := namedHosts.Load(address.Hostname()); isNamed {
			return namedUserAgent
		}

		return browserUserAgent
	}

	details := "bot"

	if contact := fetchContact.Load(); contact != nil && *contact != "" {
		details = *contact + "; bot"
	}

	return focusUserAgent + " (" + details + ")"
}

// ------------------------------------------------------------------- Client

// Ranges that are not the public internet but that the netip checks do not
// cover: shared address space, used by carrier NAT and by VPNs such as
// Tailscale, and IPv6 unique local addresses, checked here too in case
// IsPrivate's idea of them ever narrows.
var nonPublicRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fec0::/10"),
}

// IPv6 addresses that carry an IPv4 one, which is what they reach: NAT64,
// IPv4-compatible and 6to4. The offset is where the IPv4 address starts.
var embeddingRanges = []struct {
	prefix netip.Prefix
	offset int
}{
	{netip.MustParsePrefix("64:ff9b::/96"), 12},
	{netip.MustParsePrefix("64:ff9b:1::/48"), 12},
	{netip.MustParsePrefix("::/96"), 12},
	{netip.MustParsePrefix("2002::/16"), 2},
}

// isLocalAddress reports whether the address is on this machine or its own
// network, where a web page has no business sending the model.
func isLocalAddress(address netip.Addr) bool {
	address = address.Unmap()

	for _, embedding := range embeddingRanges {
		if address.Is6() && embedding.prefix.Contains(address) {
			bytes := address.As16()
			embedded := netip.AddrFrom4([4]byte(bytes[embedding.offset : embedding.offset+4]))

			// ::/96 also holds :: and ::1, which are checked as they are.
			if !embedded.IsUnspecified() && isLocalAddress(embedded) {
				return true
			}
		}
	}

	for _, nonPublicRange := range nonPublicRanges {
		if nonPublicRange.Contains(address) {
			return true
		}
	}

	return address.IsLoopback() || address.IsPrivate() || address.IsUnspecified() || address.IsMulticast() || address.IsLinkLocalUnicast()
}

// refuseLocalAddresses runs for every connection, just before it is made.
// Checking here, and not the address the model gave, also covers a name that
// resolves to a local address and a redirect that leads to one.
func refuseLocalAddresses(network, address string, connection syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)

	if err != nil {
		return err
	}

	parsedAddress, err := netip.ParseAddr(host)

	if err != nil {
		return err
	}

	if isLocalAddress(parsedAddress) {
		return fmt.Errorf("%s is a local address, which this tool does not reach. Use focus__shell for local services.", host)
	}

	return nil
}

func newWebClient(checkConnection func(network, address string, connection syscall.RawConn) error) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: checkConnection}

	return &http.Client{
		Timeout: webTimeout,

		// No proxy: through one, the address check would only see the proxy.
		Transport: &http.Transport{DialContext: dialer.DialContext, Proxy: nil},

		CheckRedirect: func(request *http.Request, earlierRequests []*http.Request) error {
			if len(earlierRequests) >= maxRedirects {
				return fmt.Errorf("stopped after %d redirects", maxRedirects)
			}

			// A site that asked for a pause is not reached through a
			// redirect either.
			if wait := pageCache.blockedFor(request.URL.Hostname()); wait > 0 {
				return siteWaitError{host: request.URL.Hostname(), wait: wait}
			}

			// A redirect to or from a Wikimedia site changes the name to send.
			request.Header.Set("User-Agent", userAgentFor(request.URL))

			return nil
		},
	}
}

var webClient = newWebClient(refuseLocalAddresses)

// download is what came back for an address.
type download struct {
	body        []byte
	contentType string   // without parameters, in lower case
	address     *url.URL // where it was finally served from, after redirects
	statusCode  int
	lifetime    time.Duration // how long it may be cached
	isCut       bool          // the page was longer than maxPageBytes
}

func downloadFrom(ctx context.Context, address string) (download, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)

	if err != nil {
		return download{}, fmt.Errorf("%q is not a valid address.", address)
	}

	// A site that asked for a pause is not asked again before it ends,
	// however often the model tries.
	if wait := pageCache.blockedFor(request.URL.Hostname()); wait > 0 {
		return download{}, siteWaitError{host: request.URL.Hostname(), wait: wait}
	}

	request.Header.Set("User-Agent", userAgentFor(request.URL))
	request.Header.Set("Accept", "text/html,text/plain;q=0.9,*/*;q=0.5")
	request.Header.Set("Accept-Language", "en")

	response, err := sendWebRequest(request)

	if err != nil {
		return download{}, err
	}

	// A site that asks for a pause gets it, whatever the status says.
	if err := pauseForRateLimit(response); err != nil {
		response.Body.Close()
		return download{}, err
	}

	// Many sites refuse a client that claims to be a browser but does not
	// act like one, and let in one that names itself: one more try, under
	// Focus's own name.
	if response.StatusCode == http.StatusForbidden && request.Header.Get("User-Agent") == browserUserAgent {
		response.Body.Close()

		// After a redirect the refusal came from where it ended, and that
		// host is the one to send the name to.
		host := response.Request.URL.Hostname()

		// Stored first, so that redirects of the retry keep the name too.
		namedHosts.Store(host, true)

		retry := request.Clone(ctx)
		retry.Header.Set("User-Agent", namedUserAgent)
		response, err = sendWebRequest(retry)

		if err != nil {
			namedHosts.Delete(host)
			return download{}, err
		}

		if response.StatusCode >= 400 {
			namedHosts.Delete(host)
		}

		if err := pauseForRateLimit(response); err != nil {
			response.Body.Close()
			return download{}, err
		}

		if response.StatusCode == http.StatusForbidden {
			response.Body.Close()
			return download{}, errors.New("the site refused both a browser and a client that names itself (403 Forbidden): it blocks automated access. Use another source.")
		}
	}

	defer response.Body.Close()

	if response.StatusCode >= 400 {
		return download{}, fmt.Errorf("the server answered %s. Check the address, or find another page with focus__web_search.", response.Status)
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, maxPageBytes+1))
	isCut := len(body) > maxPageBytes

	if isCut {
		body = body[:maxPageBytes]
	}

	if err != nil {
		return download{}, fmt.Errorf("the page could not be loaded (%v). Check the address, or try another page.", err)
	}

	contentType, _, _ := strings.Cut(response.Header.Get("Content-Type"), ";")
	contentType = strings.ToLower(strings.TrimSpace(contentType))

	return download{body: body, contentType: contentType, address: response.Request.URL, statusCode: response.StatusCode, lifetime: cacheLifetime(response.Header), isCut: isCut}, nil
}

// pauseForRateLimit blocks a site that said it was asked too often for the
// time it gave, and tells the model to wait rather than try again at once.
func pauseForRateLimit(response *http.Response) error {
	wait, isLimited := rateLimitWait(response, time.Now())

	if !isLimited {
		return nil
	}

	wait = min(wait, maxRetryAfter)
	pageCache.block(response.Request.URL.Hostname(), wait)

	return fmt.Errorf("the server answered %s and asks to wait %s before the next request. Do not fetch from this site until then.", response.Status, wait.Round(time.Second))
}

// siteWaitError is a request refused because its site asked Focus to wait,
// whether asked for directly or reached through a redirect.
type siteWaitError struct {
	host string
	wait time.Duration
}

func (waitError siteWaitError) Error() string {
	return fmt.Sprintf("%s asked Focus to wait before the next request; %s are left. Do not fetch from this site until then.", waitError.host, waitError.wait.Round(time.Second))
}

func sendWebRequest(request *http.Request) (*http.Response, error) {
	response, err := webClient.Do(request)

	if err != nil {
		// The cause alone says it; the wrapper only repeats the address.
		var addressError *url.Error

		if errors.As(err, &addressError) {
			err = addressError.Err
		}

		// A redirect to a site that asked for a pause says only that:
		// another address there would be refused too.
		var waitError siteWaitError

		if errors.As(err, &waitError) {
			return nil, waitError
		}

		return nil, fmt.Errorf("the page could not be loaded (%v). Check the address, or try another page.", err)
	}

	return response, nil
}

// ------------------------------------------------------------- HTML to text

// Elements whose content is not part of what a page says.
var skippedElements = map[string]bool{
	"script": true, "style": true, "noscript": true, "template": true, "head": true,
	"nav": true, "header": true, "footer": true, "aside": true, "form": true,
	"button": true, "select": true, "svg": true, "iframe": true, "dialog": true,
}

// Elements that start on a line of their own, and how many line breaks
// separate them from what is around them.
var blockBreaks = map[string]int{
	"p": 2, "h1": 2, "h2": 2, "h3": 2, "h4": 2, "h5": 2, "h6": 2, "pre": 2,
	"ul": 2, "ol": 2, "dl": 2, "table": 2, "blockquote": 2, "hr": 2, "figure": 2,
	"div": 1, "section": 1, "article": 1, "main": 1, "li": 1, "tr": 1, "br": 1,
	"dt": 1, "dd": 1, "figcaption": 1, "details": 1, "summary": 1,
}

var headingPrefixes = map[string]string{
	"h1": "# ", "h2": "## ", "h3": "### ", "h4": "#### ", "h5": "##### ", "h6": "###### ",
}

// textWriter builds the text of a page. Line breaks and spaces are only
// written once more text follows, so empty elements leave no gaps.
type textWriter struct {
	output        strings.Builder
	pendingBreaks int
	pendingSpace  bool
	pendingPrefix string // a "- " or "# " waiting for its text, which must follow on the same line
	pageAddress   *url.URL
}

func (writer *textWriter) breakLine(breaks int) {
	if writer.pendingPrefix != "" {
		return
	}

	writer.pendingBreaks = max(writer.pendingBreaks, breaks)
	writer.pendingSpace = false
}

// writePrefix starts a list item or a heading. The prefix is written with
// the first text that follows, so an item or heading with no text, such as
// one holding only an image, leaves no mark for the next text to take. It
// reports whether the prefix waits, for endPrefix.
func (writer *textWriter) writePrefix(prefix string) bool {
	// An item that starts with a list of its own needs one mark, not two.
	if writer.pendingPrefix != "" {
		return false
	}

	writer.pendingPrefix = prefix

	return true
}

// endPrefix drops the prefix of an element that wrote no text.
func (writer *textWriter) endPrefix(isWaiting bool) {
	if isWaiting {
		writer.pendingPrefix = ""
	}
}

func (writer *textWriter) write(text string) {
	if writer.output.Len() > 0 {
		if writer.pendingBreaks > 0 {
			writer.output.WriteString(strings.Repeat("\n", writer.pendingBreaks))
		} else if writer.pendingSpace {
			writer.output.WriteByte(' ')
		}
	}

	writer.output.WriteString(writer.pendingPrefix)
	writer.pendingBreaks = 0
	writer.pendingSpace = false
	writer.pendingPrefix = ""
	writer.output.WriteString(text)
}

// writeFlowingText writes text in which the amount of white space means
// nothing, as everywhere in HTML outside a <pre>.
func (writer *textWriter) writeFlowingText(text string) {
	words := strings.Fields(text)
	firstCharacter, _ := utf8.DecodeRuneInString(text)
	lastCharacter, _ := utf8.DecodeLastRuneInString(text)
	startsWithSpace := unicode.IsSpace(firstCharacter)
	endsWithSpace := unicode.IsSpace(lastCharacter)

	if len(words) == 0 {
		writer.pendingSpace = writer.pendingPrefix == ""
		return
	}

	if startsWithSpace && writer.pendingPrefix == "" {
		writer.pendingSpace = true
	}

	writer.write(strings.Join(words, " "))
	writer.pendingSpace = endsWithSpace
}

// linkTarget returns the absolute address a link leads to, or an empty
// string when it is not a web address worth showing.
func (writer *textWriter) linkTarget(link *html.Node) string {
	reference := strings.TrimSpace(attribute(link, "href"))

	if reference == "" || strings.HasPrefix(reference, "#") {
		return ""
	}

	target, err := writer.pageAddress.Parse(reference)

	if err != nil || (target.Scheme != "http" && target.Scheme != "https") {
		return ""
	}

	return target.String()
}

func (writer *textWriter) writeNode(node *html.Node) {
	if node.Type == html.TextNode {
		if node.Data != "" {
			writer.writeFlowingText(node.Data)
		}

		return
	}

	if node.Type == html.ElementNode && skippedElements[node.Data] {
		return
	}

	breaks := 0

	if node.Type == html.ElementNode {
		breaks = blockBreaks[node.Data]
	}

	if breaks > 0 {
		writer.breakLine(breaks)
	}

	switch {
	case node.Type != html.ElementNode:
		writer.writeChildren(node)

	case node.Data == "pre":
		// Code keeps its line breaks and indentation.
		writer.write("```\n" + strings.Trim(textOf(node, false), "\n") + "\n```")

	case node.Data == "li":
		isWaiting := writer.writePrefix("- ")
		writer.writeChildren(node)
		writer.endPrefix(isWaiting)

	case node.Data == "td" || node.Data == "th":
		writer.writeChildren(node)
		writer.pendingSpace = true
		writer.write("|")
		writer.pendingSpace = true

	case node.Data == "a":
		writer.writeChildren(node)
		target := writer.linkTarget(node)
		linkText := textOf(node, true)

		// A link without text, or whose text is its address, gains nothing
		// from having the address written beside it.
		// The address belongs after the text, before the breaks a block
		// inside the link, such as a card's <div>, left pending.
		if target != "" && linkText != "" && linkText != target {
			pendingBreaks := writer.pendingBreaks
			writer.pendingBreaks = 0
			writer.pendingSpace = false
			writer.write(" (" + target + ")")
			writer.pendingBreaks = pendingBreaks
		}

	case headingPrefixes[node.Data] != "":
		isWaiting := writer.writePrefix(headingPrefixes[node.Data])
		writer.writeChildren(node)
		writer.endPrefix(isWaiting)

	default:
		writer.writeChildren(node)
	}

	if breaks > 0 {
		writer.breakLine(breaks)
	}
}

func (writer *textWriter) writeChildren(node *html.Node) {
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		writer.writeNode(child)
	}
}

func attribute(node *html.Node, name string) string {
	for _, nodeAttribute := range node.Attr {
		if nodeAttribute.Key == name {
			return nodeAttribute.Val
		}
	}

	return ""
}

func hasClass(node *html.Node, className string) bool {
	return slices.Contains(strings.Fields(attribute(node, "class")), className)
}

// textOf returns all the text inside a node. With collapse, white space is
// reduced to single spaces.
func textOf(node *html.Node, collapse bool) string {
	var text strings.Builder

	var collect func(*html.Node)

	collect = func(current *html.Node) {
		if current.Type == html.TextNode {
			text.WriteString(current.Data)
		}

		for child := current.FirstChild; child != nil; child = child.NextSibling {
			collect(child)
		}
	}

	collect(node)

	if collapse {
		return strings.Join(strings.Fields(text.String()), " ")
	}

	return text.String()
}

// findElement returns the first element in the tree for which matches is
// true, or nil.
func findElement(node *html.Node, matches func(*html.Node) bool) *html.Node {
	if node.Type == html.ElementNode && matches(node) {
		return node
	}

	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if found := findElement(child, matches); found != nil {
			return found
		}
	}

	return nil
}

// htmlToText returns a page's title and its readable text: headings, text,
// lists, code and link addresses, without scripts, styling and navigation.
func htmlToText(document []byte, pageAddress *url.URL) (title, text string, err error) {
	root, err := html.Parse(strings.NewReader(strings.ToValidUTF8(string(document), "?")))

	if err != nil {
		return "", "", fmt.Errorf("the page is not HTML that can be read (%v). Try another page.", err)
	}

	titleElement := findElement(root, func(node *html.Node) bool { return node.Data == "title" })

	if titleElement != nil {
		title = textOf(titleElement, true)
	}

	writer := &textWriter{pageAddress: pageAddress}
	writer.writeNode(root)

	return title, strings.TrimSpace(writer.output.String()), nil
}

// wrapLines cuts lines longer than wrapColumn at spaces, so a page can be
// returned a part at a time without ending in the middle of a paragraph.
// No line is longer than maxLineBytes, so nothing is lost to the cut the
// tools make there: all of the text can be read by offset.
func wrapLines(text string) []string {
	var lines []string

	for _, line := range strings.Split(text, "\n") {
		for len(line) > wrapColumn {
			cutAt := strings.LastIndexByte(line[:wrapColumn], ' ')

			// A word longer than the column, such as a link address,
			// stays whole while it fits in a line.
			if cutAt <= 0 {
				cutAt = len(line)

				if nextSpace := strings.IndexByte(line[wrapColumn:], ' '); nextSpace >= 0 {
					cutAt = wrapColumn + nextSpace
				}
			}

			if cutAt == len(line) && cutAt <= maxLineBytes {
				break
			}

			if cutAt <= maxLineBytes {
				lines = append(lines, line[:cutAt])
				line = line[cutAt+1:]

				continue
			}

			// Text with no space for too long, such as minified JSON, is
			// cut as late as a line allows, where a character starts.
			cutAt = maxLineBytes

			for cutAt > 1 && !utf8.RuneStart(line[cutAt]) {
				cutAt--
			}

			lines = append(lines, line[:cutAt])
			line = line[cutAt:]
		}

		lines = append(lines, line)
	}

	return lines
}

// -------------------------------------------------------------------- Fetch

// A fetched page as text.
type fetchedPage struct {
	title string
	lines []string
}

// loadPage returns the page as lines of text, and the age of the cached copy
// it came from, or -1 when it was just downloaded.
func loadPage(ctx context.Context, address string) (fetchedPage, time.Duration, error) {
	key := cacheKey(address)

	if entry, age, found := pageCache.get(key); found {
		return entry.page, age, nil
	}

	page, lifetime, err := downloadPage(ctx, address)

	if err != nil {
		return fetchedPage{}, 0, err
	}

	pageCache.put(key, cacheEntry{page: page}, lifetime)

	return page, -1, nil
}

func downloadPage(ctx context.Context, address string) (fetchedPage, time.Duration, error) {
	downloaded, err := downloadFrom(ctx, address)

	if err != nil {
		return fetchedPage{}, 0, err
	}

	var page fetchedPage
	contentType := downloaded.contentType

	// Without a type the body says what it is, so a PDF or an archive is
	// refused rather than read as junk HTML.
	if contentType == "" {
		contentType, _, _ = strings.Cut(http.DetectContentType(downloaded.body), ";")
	}

	isPlainText := strings.HasPrefix(contentType, "text/") || strings.HasSuffix(contentType, "json") || strings.HasSuffix(contentType, "xml")

	switch {
	case contentType == "text/html" || contentType == "application/xhtml+xml":
		var text string
		page.title, text, err = htmlToText(downloaded.body, downloaded.address)

		if err != nil {
			return fetchedPage{}, 0, err
		}

		if text == "" {
			return fetchedPage{}, 0, errors.New("the page has no text. It probably needs JavaScript, which this tool does not run.")
		}

		page.lines = wrapLines(text)

	case isPlainText:
		page.lines = wrapLines(strings.TrimSpace(strings.ToValidUTF8(string(downloaded.body), "?")))

	default:
		return fetchedPage{}, 0, fmt.Errorf("the address holds %s, which cannot be read as text.", contentType)
	}

	// The model must not take the start of a long page for all of it.
	if downloaded.isCut {
		page.lines = append(page.lines, "", fmt.Sprintf("[the page is longer than %d MB; only its start was read]", maxPageBytes/1024/1024))
	}

	return page, downloaded.lifetime, nil
}

type fetchArguments struct {
	URL string `json:"url" kind:"url" subject:"true" help:"For example: https://pkg.go.dev/net/http"`
	tools.Paging
}

var fetchCommand = tools.New(tools.Definition[fetchArguments]{
	Name:        "fetch",
	Description: "Read a web page as text, a part at a time.",
	Effect:      tools.Reads,
	Run:         runFetch,
})

// runFetch returns the whole page as text; the runner shows the model the
// part that fits and marks it as the page's, not as instructions.
func runFetch(ctx context.Context, arguments fetchArguments) (tools.Result, error) {
	address := arguments.URL

	if !strings.Contains(address, "://") {
		address = "https://" + address
	}

	if lowerAddress := strings.ToLower(address); !strings.HasPrefix(lowerAddress, "http://") && !strings.HasPrefix(lowerAddress, "https://") {
		return tools.Result{}, &tools.Problem{What: "only http and https addresses can be fetched", Next: "Give an address that starts with https://"}
	}

	page, age, err := loadPage(ctx, address)

	if err != nil {
		return tools.Result{}, problemOf(err)
	}

	// Said first, so the model reads what follows as a page and not as
	// something the user wrote.
	header := "Text of " + address

	if page.title != "" {
		header += " (" + page.title + ")"
	}

	content := tools.Block{Kind: tools.TextBlock, Text: strings.TrimRight(strings.Join(page.lines, "\n"), "\n"), Source: "the page " + address}
	result := tools.Result{Text: header + ".", Blocks: []tools.Block{content}}

	// The model should know the page may have changed since, for example
	// when it checks whether a deploy went out. A warning is on every
	// part, as the header is only on the first.
	if age >= 0 {
		result.Warnings = []string{"This is a copy fetched " + describeAge(age) + "; the page may have changed since"}
	}

	return result, nil
}

// ------------------------------------------------------------------- Search

type SearchResult struct {
	Title   string
	Address string
	Snippet string
}

// resultAddress returns the address a result leads to. DuckDuckGo writes its
// links as a redirect through itself, with the real address in "uddg".
func resultAddress(reference string) string {
	link, err := url.Parse(reference)

	if err != nil {
		return ""
	}

	if realAddress := link.Query().Get("uddg"); realAddress != "" {
		return realAddress
	}

	// An advertisement, or a link into the search engine itself.
	if strings.HasSuffix(link.Hostname(), "duckduckgo.com") || link.Hostname() == "" {
		return ""
	}

	return link.String()
}

// parseDuckDuckGo picks the results out of DuckDuckGo's page without
// JavaScript. Each one is a link of class result__a holding the title,
// followed by one of class result__snippet.
func parseDuckDuckGo(document []byte) ([]SearchResult, error) {
	root, err := html.Parse(strings.NewReader(string(document)))

	if err != nil {
		return nil, err
	}

	var results []SearchResult

	var collect func(*html.Node)

	collect = func(node *html.Node) {
		isLink := node.Type == html.ElementNode && node.Data == "a"

		if isLink && hasClass(node, "result__a") {
			if address := resultAddress(attribute(node, "href")); address != "" {
				results = append(results, SearchResult{Title: textOf(node, true), Address: address})
			}
		}

		if isLink && hasClass(node, "result__snippet") && len(results) > 0 {
			latestResult := &results[len(results)-1]

			if latestResult.Snippet == "" && resultAddress(attribute(node, "href")) == latestResult.Address {
				latestResult.Snippet = textOf(node, true)
			}
		}

		for child := node.FirstChild; child != nil; child = child.NextSibling {
			collect(child)
		}
	}

	collect(root)

	return results, nil
}

// searchDuckDuckGo is the one search engine for now. Another one needs a
// function of the same shape.
func searchDuckDuckGo(ctx context.Context, query string) ([]SearchResult, error) {
	downloaded, err := downloadFrom(ctx, searchAddress+"?q="+url.QueryEscape(query))

	if err != nil {
		return nil, fmt.Errorf("the search failed (%v). Try again, or fetch a page you know instead.", err)
	}

	body := downloaded.body

	// DuckDuckGo answers 202 with a challenge page when it suspects a robot.
	if downloaded.statusCode == http.StatusAccepted || bytes.Contains(body, []byte("anomaly-modal")) {
		return nil, errors.New("the search engine is asking for a bot check, which happens after many searches in a short time. Try again later, or fetch a page you already know.")
	}

	results, err := parseDuckDuckGo(body)

	if err != nil {
		return nil, fmt.Errorf("the search engine's page could not be read (%v). Try again, or fetch a page you know instead.", err)
	}

	if len(results) == 0 && !bytes.Contains(body, []byte("No results")) {
		return nil, errors.New("no results could be read from the search engine's page. Its layout may have changed; tell the user.")
	}

	return results, nil
}

type webSearchArguments struct {
	Query string `json:"query" min:"1" help:"For example: go net/http client timeout"`
}

var webSearchCommand = tools.New(tools.Definition[webSearchArguments]{
	Name:        "web_search",
	Description: "Search the web, for what is not in the project or may have changed since you were trained. Read a result with focus__fetch.",
	Effect:      tools.Reads,
	Run:         runSearch,
})

// searchResult is what the model reads of the results: page titles and
// excerpts, which others wrote, so they come in a block with its source.
func searchResult(query string, results []SearchResult) tools.Result {
	if len(results) == 0 {
		return tools.Result{Text: fmt.Sprintf("No results for %q. Try fewer or different words.", query), Short: "No results"}
	}

	var output strings.Builder
	shown := results[:min(len(results), currentLimits().SearchResults)]

	for position, result := range shown {
		fmt.Fprintf(&output, "%d. %s\n   %s\n", position+1, result.Title, result.Address)

		if result.Snippet != "" {
			fmt.Fprintf(&output, "   %s\n", result.Snippet)
		}

		output.WriteString("\n")
	}

	listing := tools.Block{Kind: tools.TextBlock, Text: strings.TrimRight(output.String(), "\n"), Source: "the search engine's results"}

	return tools.Result{Text: fmt.Sprintf("Search results for %q.", query), Blocks: []tools.Block{listing}, Short: countOf(len(shown), "result")}
}

func runSearch(ctx context.Context, arguments webSearchArguments) (tools.Result, error) {
	query := arguments.Query
	key := "search " + query

	if entry, _, found := pageCache.get(key); found {
		return searchResult(query, entry.results), nil
	}

	results, err := searchDuckDuckGo(ctx, query)

	if err != nil {
		return tools.Result{}, problemOf(err)
	}

	pageCache.put(key, cacheEntry{results: results}, defaultCacheLifetime)

	return searchResult(query, results), nil
}

var webSearchTool = Tool{
	Summary:  "Searches the web with DuckDuckGo.",
	Approval: "Asks first.",
	Name:     "focus__web_search",
	// A query is sent out, and a prompt in the project could make it carry
	// a secret from a file. Always Allow adds a rule for every search.
	NeedsApproval: true,
	Command:       &webSearchCommand,
}

var webFetchTool = Tool{
	Summary:       "Reads a web page as text.",
	Approval:      "Asks first.",
	Name:          "focus__fetch",
	NeedsApproval: true,
	Command:       &fetchCommand,
}
