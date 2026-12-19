package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The page is reached on a loopback port, and every process on this
// machine can open that port, those of other users included. Host and
// Origin checks stop only browsers. So every request must also carry a
// secret that the page holds: a cookie that the link Focus prints sets
// once. Commands Focus runs could read it, but they already run with the
// user's own rights, which reach further than the page does.
//
// The secret is kept in the user's runtime directory, which only the user
// can read, so that it lasts until the next reboot and a bookmarked page
// keeps working across restarts. Without a runtime directory it lasts one
// run.

const accessTokenParameter = "token"

// The cookie's life. The secret itself lasts until the next reboot, which
// no date can say, so the cookie lasts as long as a browser keeps one: 400
// days is the most Chrome allows. Without it the cookie would end when the
// browser closes, and a bookmarked page would be refused.
const accessCookieSeconds = 400 * 24 * 60 * 60

type pageAccess struct {
	listenAddress string
	token         string
	cookieName    string // per port: a browser shares cookies across the ports of a host
	allowedHosts  map[string]bool
}

func newPageAccess(projectDirectory, listenAddress string) (*pageAccess, error) {
	token, err := loadAccessToken(projectDirectory, listenAddress)

	if err != nil {
		return nil, err
	}

	// checkLoopback has already refused an address without a host, and
	// pageAddress has put in the port an empty or zero one was given.
	host, port, _ := net.SplitHostPort(listenAddress)
	access := &pageAccess{listenAddress: listenAddress, token: token, cookieName: "focus_" + port, allowedHosts: map[string]bool{listenAddress: true}}

	if host == "127.0.0.1" {
		access.allowedHosts["localhost:"+port] = true
	}

	return access, nil
}

// pageAddress is the address the page is reached at: the configured one,
// with the port the system picked when it named none or port 0.
func pageAddress(listenAddress string, listenerAddress net.Addr) string {
	host, port, err := net.SplitHostPort(listenAddress)

	if err != nil || (port != "" && port != "0") {
		return listenAddress
	}

	_, pickedPort, err := net.SplitHostPort(listenerAddress.String())

	if err != nil {
		return listenAddress
	}

	return net.JoinHostPort(host, pickedPort)
}

// link is the address that lets a browser in, to print at start-up.
func (access *pageAccess) link() string {
	return "http://" + access.listenAddress + "/?" + accessTokenParameter + "=" + access.token
}

// loadAccessToken reads the secret for this project and address, or makes
// one. The file is readable by this user only.
func loadAccessToken(projectDirectory, listenAddress string) (string, error) {
	tokenPath := accessTokenPath(projectDirectory, listenAddress)

	if tokenPath != "" {
		if data, err := os.ReadFile(tokenPath); err == nil {
			if saved := strings.TrimSpace(string(data)); len(saved) == 64 {
				return saved, nil
			}
		}
	}

	secret := make([]byte, 32)

	if _, err := rand.Read(secret); err != nil {
		return "", errors.New("no random numbers for the page's secret: " + err.Error())
	}

	token := hex.EncodeToString(secret)

	if tokenPath != "" {
		// Failing to keep it only means a new link after the next start.
		if os.MkdirAll(filepath.Dir(tokenPath), 0o700) == nil {
			os.WriteFile(tokenPath, []byte(token+"\n"), 0o600)
		}
	}

	return token, nil
}

// accessTokenPath is where the secret is kept: in the runtime directory.
// Empty when there is none.
func accessTokenPath(projectDirectory, listenAddress string) string {
	runtimeDirectory := os.Getenv("XDG_RUNTIME_DIR")

	if runtimeDirectory == "" {
		runtimeDirectory = "/run/user/" + strconv.Itoa(os.Getuid())
	}

	if info, err := os.Stat(runtimeDirectory); err != nil || !info.IsDir() {
		return ""
	}

	name := sha256.Sum256([]byte(projectDirectory + "\x00" + listenAddress))

	return filepath.Join(runtimeDirectory, "focus", hex.EncodeToString(name[:8])+".token")
}

func (access *pageAccess) hasValidCookie(request *http.Request) bool {
	cookie, err := request.Cookie(access.cookieName)

	return err == nil && subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(access.token)) == 1
}

// guard lets a request through only from the page: to this address, from
// this page's origin for anything that changes something, and with the
// secret. The printed link trades the secret in the address for the
// cookie, then sends the browser to the page without it.
func (access *pageAccess) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if !access.allowedHosts[request.Host] {
			http.Error(response, "forbidden host", http.StatusForbidden)
			return
		}

		// GET and HEAD only read, and a browser sends no Origin with them
		// on the same site.
		isReading := request.Method == http.MethodGet || request.Method == http.MethodHead

		if !isReading && request.Header.Get("Origin") != "http://"+request.Host {
			http.Error(response, "forbidden origin", http.StatusForbidden)
			return
		}

		if offered := request.URL.Query().Get(accessTokenParameter); offered != "" && request.URL.Path == "/" && request.Method == http.MethodGet {
			if subtle.ConstantTimeCompare([]byte(offered), []byte(access.token)) != 1 {
				http.Error(response, "This link is out of date. Open the link Focus printed when it started.", http.StatusForbidden)
				return
			}

			http.SetCookie(response, &http.Cookie{Name: access.cookieName, Value: access.token, Path: "/", MaxAge: accessCookieSeconds, HttpOnly: true, SameSite: http.SameSiteStrictMode})
			http.Redirect(response, request, "/", http.StatusSeeOther)
			return
		}

		if !access.hasValidCookie(request) {
			http.Error(response, "Open the link Focus printed when it started; it lets this browser in.", http.StatusUnauthorized)
			return
		}

		next.ServeHTTP(response, request)
	})
}
