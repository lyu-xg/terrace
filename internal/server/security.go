package server

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/lyu-xg/terrace/internal/config"
)

type security struct {
	requireSSO, allowLocalSSO bool
	allowRemoteHost           bool
	userHeader, subHeader     string
	expectedOrigin            string
	proxies                   []netip.Prefix
	federationMux             *http.ServeMux // nil unless explicitly enabled
}

func newSecurity(cfg *config.Config) (security, error) {
	s := security{
		requireSSO: cfg.RequireSSO, allowLocalSSO: cfg.AllowLocalSSO,
		userHeader: cfg.AuthUserHeader, subHeader: cfg.AuthSubHeader,
	}
	if s.userHeader == "" {
		s.userHeader = "X-SSO-User"
	}
	if s.subHeader == "" {
		s.subHeader = "X-SSO-Sub"
	}
	if cfg.ExpectedOrigin != "" {
		s.expectedOrigin = canonicalOrigin(cfg.ExpectedOrigin)
		if s.expectedOrigin == "" {
			return s, fmt.Errorf("invalid expected HTTP Origin %q", cfg.ExpectedOrigin)
		}
	}
	for _, value := range cfg.TrustedProxies {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return s, fmt.Errorf("invalid trusted proxy CIDR %q: %w", value, err)
		}
		s.proxies = append(s.proxies, prefix)
	}
	return s, nil
}

func (s security) trustedProxy(r *http.Request) bool {
	if unixRequest(r) {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	// An unset allowlist permits a loopback reverse proxy for local development.
	// An explicit list replaces that fallback. Forwarded IP headers play no part.
	if len(s.proxies) == 0 {
		return ip.IsLoopback()
	}
	return slices.ContainsFunc(s.proxies, func(prefix netip.Prefix) bool {
		return prefix.Contains(ip) || prefix.Contains(ip.Unmap())
	})
}

func unixRequest(r *http.Request) bool {
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	return ok && local.Network() == "unix"
}

func localHost(host string) bool {
	u, err := url.Parse("http://" + host)
	if err != nil || u.Host != host {
		return false
	}
	if strings.EqualFold(u.Hostname(), "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(u.Hostname())
	return err == nil && ip.Unmap().IsLoopback()
}

func (s security) identity(r *http.Request) (user, sub string) {
	if !s.trustedProxy(r) {
		return "", ""
	}
	user, err := url.PathUnescape(r.Header.Get(s.userHeader))
	if err != nil {
		user = r.Header.Get(s.userHeader)
	}
	return strings.TrimSpace(user), strings.TrimSpace(r.Header.Get(s.subHeader))
}

func (s security) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.federationMux != nil && strings.HasPrefix(r.URL.Path, federationPrefix) {
			// Never let ServeMux clean an ambiguous path into another namespace.
			path := r.URL.Path
			if r.URL.EscapedPath() != path || strings.Contains(path, "..") ||
				strings.Contains(path, "//") || strings.Contains(path+"/", "/./") ||
				len(r.Header.Values("Origin")) != 0 {
				writeError(w, r, forbidden("Invalid federation request"))
				return
			}
			req := r.Clone(r.Context())
			req.Header.Del("Cookie")
			req.Header.Del(s.userHeader)
			req.Header.Del(s.subHeader)
			s.federationMux.ServeHTTP(w, req)
			return
		}
		// A default loopback listener must not accept arbitrary DNS
		// authorities, even if a browser sends a matching Origin.
		if !s.requireSSO && !s.allowRemoteHost && !unixRequest(r) && !localHost(r.Host) &&
			(s.expectedOrigin == "" || !strings.HasSuffix(s.expectedOrigin, "://"+strings.ToLower(r.Host))) {
			writeError(w, r, forbidden("Host is not allowed"))
			return
		}
		if r.URL.Path != "/healthz" && s.requireSSO {
			user, sub := s.identity(r)
			if user == "" || sub == "" {
				writeError(w, r, forbidden("SSO authentication required"))
				return
			}
			if !s.allowLocalSSO && strings.HasPrefix(sub, "local:") {
				writeError(w, r, forbidden("Local accounts cannot access shell-capable project workspaces"))
				return
			}
		}
		ws := r.URL.Path == "/ws" || r.URL.Path == "/ws/chat"
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			if !s.checkOrigin(r, ws) {
				writeError(w, r, forbidden("Origin is not allowed"))
				return
			}
		default:
			if ws && !s.checkOrigin(r, true) {
				writeError(w, r, forbidden("Origin is not allowed"))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s security) checkOrigin(r *http.Request, ws bool) bool {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return !ws || s.expectedOrigin == ""
	}
	if len(origins) != 1 {
		return false
	}
	origin := canonicalOrigin(origins[0])
	if origin == "" {
		return false
	}
	if s.expectedOrigin != "" {
		return origin == s.expectedOrigin
	}
	scheme := "http"
	if r.TLS != nil || (s.trustedProxy(r) && r.Header.Get("X-Forwarded-Proto") == "https") {
		scheme = "https"
	}
	return origin == canonicalOrigin(scheme+"://"+r.Host)
}

func canonicalOrigin(value string) string {
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || (u.Path != "" && u.Path != "/") || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	port := u.Port()
	host := strings.ToLower(u.Hostname())
	if port != "" && !(port == "80" && u.Scheme == "http") && !(port == "443" && u.Scheme == "https") {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return u.Scheme + "://" + host
}
