// Package oauthresource resolves the externally visible MCP resource URL.
package oauthresource

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// Resolve uses publicURL as the canonical origin when configured. Forwarded
// headers are considered only when the TCP peer is loopback, as with a local
// reverse proxy or Cloudflare Tunnel agent. A trusted proxy cannot override
// the configured public host or downgrade its scheme.
func Resolve(r *http.Request, publicURL, path string) string {
	path = strings.TrimSpace(path)
	if path == "" || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#") {
		path = "/mcp"
	}
	publicURL = strings.TrimSpace(publicURL)

	// Match the TypeScript resolver for direct local development: a real
	// loopback peer connecting to a loopback Host uses that exact local
	// origin even when oauth.public_url is configured for remote access.
	// Requiring a loopback TCP peer prevents a remote caller from spoofing
	// a loopback Host header to bypass the configured public origin.
	if r != nil && r.TLS == nil && trustedProxy(r) && isLoopbackHost(r.Host) &&
		strings.TrimSpace(r.Header.Get("X-Forwarded-Host")) == "" &&
		strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")) == "" {
		return "http://" + strings.TrimSpace(r.Host) + path
	}

	if publicURL != "" {
		parsed, err := url.Parse(publicURL)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
			return ""
		}
		if trustedProxy(r) {
			forwardedHost := first(r.Header.Get("X-Forwarded-Host"))
			if forwardedHost != "" && !strings.EqualFold(forwardedHost, parsed.Host) {
				return ""
			}
			forwardedProto := strings.ToLower(first(r.Header.Get("X-Forwarded-Proto")))
			if forwardedProto != "" && forwardedProto != "https" {
				return ""
			}
		}
		return strings.TrimRight(parsed.Scheme+"://"+parsed.Host, "/") + path
	}

	host := strings.TrimSpace(r.Host)
	proto := ""
	if trustedProxy(r) {
		if forwardedHost := first(r.Header.Get("X-Forwarded-Host")); forwardedHost != "" {
			host = forwardedHost
		}
		proto = strings.ToLower(first(r.Header.Get("X-Forwarded-Proto")))
	}
	if proto == "" {
		if r.TLS != nil {
			proto = "https"
		} else if isLoopbackHost(host) {
			proto = "http"
		}
	}
	if proto != "https" && !(proto == "http" && isLoopbackHost(host)) {
		return ""
	}
	parsed, err := url.Parse(proto + "://" + host)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host + path
}

func first(value string) string { return strings.TrimSpace(strings.Split(value, ",")[0]) }

func trustedProxy(r *http.Request) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.Trim(strings.TrimSpace(r.RemoteAddr), "[]")
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isLoopbackHost(host string) bool {
	parsed, err := url.Parse("http://" + host)
	if err != nil || parsed.User != nil || parsed.Host == "" || parsed.Path != "" {
		return false
	}
	name := strings.Trim(parsed.Hostname(), "[]")
	return name == "localhost" || name == "127.0.0.1" || name == "::1"
}
