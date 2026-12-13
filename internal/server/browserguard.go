package server

import (
	"net/http"
	"net/url"
	"strings"
)

// browserRequestAllowed classifies browser-originated requests. Any request
// carrying an Origin or a Sec-Fetch-Site header counts as a browser request
// and must target a loopback Host (DNS-rebinding pages control Host, so
// Origin == Host alone is not evidence of same-origin). It then allows
// same-origin requests and the vscode-file/vscode-webview schemes (Electron
// webview contexts web pages cannot forge), and rejects cross-origin web
// pages, the literal "null" origin, and every other scheme (extensions,
// file, data, unknown). Requests with no Origin and no Sec-Fetch-Site are
// trusted as non-browser clients (IDE, CLI, sidecar) and skip the Host
// check; residual risk: header-stripping clients. The reason is a fixed
// string safe to return to clients; header values are never echoed.
func browserRequestAllowed(r *http.Request) (bool, string) {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	secFetchSite := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))
	if (origin != "" || secFetchSite != "") && !isAllowedLoopbackHost(r.Host) {
		return false, "non-loopback Host for browser request blocked for security"
	}
	sameOrigin := isSameOrigin(origin, r)
	switch strings.ToLower(secFetchSite) {
	case "cross-site", "same-site":
		if !sameOrigin {
			return false, "cross-site browser request blocked for security"
		}
	}
	if origin == "" || sameOrigin {
		return true, ""
	}
	if strings.EqualFold(origin, "null") {
		return false, "null-origin browser request blocked for security"
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false, "malformed Origin blocked for security"
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return false, "cross-origin browser request blocked for security"
	case "vscode-file", "vscode-webview":
		return true, ""
	default:
		return false, "unsupported Origin scheme blocked for security"
	}
}

// isSameOrigin reports whether origin equals the request's own scheme+host
// (case-insensitive), with https allowed only when the request came over TLS.
func isSameOrigin(origin string, r *http.Request) bool {
	if origin == "" || r.Host == "" {
		return false
	}
	if strings.EqualFold(origin, "http://"+r.Host) {
		return true
	}
	return r.TLS != nil && strings.EqualFold(origin, "https://"+r.Host)
}

// protectGeminiProxy rejects unsafe browser requests on the wire-proxy routes
// before any provider credential is attached: browser requests (Origin or
// Sec-Fetch-Site present) must target a loopback Host and pass the origin
// policy in browserRequestAllowed. Requests with no Origin and no
// Sec-Fetch-Site are trusted as non-browser clients (IDE, CLI, sidecar;
// residual risk: header-stripping clients) and keep skipping the Host check:
// IDE paths can legitimately arrive with a non-loopback Host (googleapis.com
// via the local TLS cert / cloud_code_endpoint). No CORS headers are set on
// these routes, including on OPTIONS.
func protectGeminiProxy(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ok, reason := browserRequestAllowed(r); !ok {
			writeGeminiError(w, http.StatusForbidden, reason)
			return
		}
		next(w, r)
	}
}
