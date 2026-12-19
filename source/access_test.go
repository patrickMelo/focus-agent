package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestPageAccess(test *testing.T) {
	test.Setenv("XDG_RUNTIME_DIR", test.TempDir())

	projectDirectory := test.TempDir()
	address := "127.0.0.1:7879"
	origin := "http://" + address

	access, err := newPageAccess(projectDirectory, address)

	if err != nil {
		test.Fatal(err)
	}

	handler := access.guard(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.WriteHeader(http.StatusTeapot)
	}))

	// A "Host" header sets the request's host, which is otherwise the
	// listen address.
	send := func(method, target string, headers map[string]string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, target, nil)
		request.Host = address

		for name, value := range headers {
			if name == "Host" {
				request.Host = value
				continue
			}

			request.Header.Set(name, value)
		}

		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)

		return recorder
	}

	// A local process that sets Host and Origin, as any program can,
	// still gets nothing without the secret.
	if code := send("POST", "/toggles", map[string]string{"Origin": origin}).Code; code != http.StatusUnauthorized {
		test.Errorf("a request without the secret got %d", code)
	}

	if code := send("GET", "/?token=wrong", nil).Code; code != http.StatusForbidden {
		test.Errorf("a wrong token got %d", code)
	}

	// The printed link sets the cookie and sends the browser on.
	login := send("GET", strings.TrimPrefix(access.link(), origin), nil)
	cookies := login.Result().Cookies()

	if login.Code != http.StatusSeeOther || len(cookies) != 1 || cookies[0].Name != "focus_7879" || !cookies[0].HttpOnly || cookies[0].MaxAge != accessCookieSeconds {
		test.Fatalf("the link answered %d with cookies %v", login.Code, cookies)
	}

	if location := login.Header().Get("Location"); location != "/" {
		test.Errorf("the link sent the browser to %q", location)
	}

	cookie := cookies[0].Name + "=" + cookies[0].Value

	if code := send("POST", "/toggles", map[string]string{"Origin": origin, "Cookie": cookie}).Code; code != http.StatusTeapot {
		test.Errorf("the page's request got %d", code)
	}

	if code := send("POST", "/toggles", map[string]string{"Origin": "http://evil.example", "Cookie": cookie}).Code; code != http.StatusForbidden {
		test.Errorf("another origin got %d", code)
	}

	// A page on another name, as DNS rebinding would give, is refused even
	// with the cookie; localhost is the same machine and is let in.
	if code := send("GET", "/", map[string]string{"Host": "evil.example:7879", "Cookie": cookie}).Code; code != http.StatusForbidden {
		test.Errorf("another host got %d", code)
	}

	if code := send("GET", "/", map[string]string{"Host": "localhost:7879", "Cookie": cookie}).Code; code != http.StatusTeapot {
		test.Errorf("localhost got %d", code)
	}

	// The secret lasts across restarts, in a file only this user can read.
	again, err := newPageAccess(projectDirectory, address)

	if err != nil {
		test.Fatal(err)
	}

	if again.token != access.token {
		test.Error("the token changed between runs")
	}

	info, err := os.Stat(accessTokenPath(projectDirectory, address))

	if err != nil || info.Mode().Perm() != 0o600 {
		test.Errorf("token file: %v %v", info, err)
	}
}

// An address with no port or port 0 has the system pick one; the link and
// the allowed hosts must name that port, or every request is refused.
func TestPageAddressPickedPort(test *testing.T) {
	picked := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 41234}
	testCases := map[string]string{
		"127.0.0.1:0":    "127.0.0.1:41234",
		"127.0.0.1:":     "127.0.0.1:41234",
		"localhost:0":    "localhost:41234",
		"[::1]:0":        "[::1]:41234",
		"127.0.0.1:7879": "127.0.0.1:7879",
	}

	for listenAddress, expected := range testCases {
		if address := pageAddress(listenAddress, picked); address != expected {
			test.Errorf("%q gave %q, want %q", listenAddress, address, expected)
		}
	}
}
