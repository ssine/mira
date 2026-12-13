package miraserver

import (
	"net/http"
	"strings"

	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

// Called after preview dispatch, before both the REST and channel routers.
// A Host alias may still carry Node traffic, but never a shared browser login.
func (s *Server) handleWebRouting(w http.ResponseWriter, r *http.Request) bool {
	config := s.config.Foundation
	routes := config.WebRouting
	if len(routes.Origins) == 0 {
		return false
	}
	origin := r.Header.Get("Origin")
	path := r.URL.Path
	api := strings.HasPrefix(path, "/v1/")
	if !api && path != "/healthz" {
		return false
	}
	if !routes.Target(r, config.TrustProxyHeaders) {
		if api && (strings.HasPrefix(path, "/v1/admin/") || len(r.CookiesNamed(foundation.SharedCookiePrefix+routes.CookieDomain)) > 0) {
			http.Error(w, "unconfigured console origin", http.StatusForbidden)
			return true
		}
		return false
	}
	w.Header().Add("Vary", "Origin")
	if origin == "" {
		// Same-origin reads and native Node requests often omit Origin.
		write := r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions
		if !write || (path != "/v1/admin/login" && len(r.CookiesNamed(foundation.SharedCookiePrefix+routes.CookieDomain)) == 0) {
			return false
		}
	}
	if !routes.Allows(origin) || len(r.Header.Values("Origin")) != 1 {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return true
	}
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", origin)
	h.Set("Access-Control-Allow-Credentials", "true")
	h.Set("Access-Control-Expose-Headers", "Content-Range, Content-Disposition, ETag, Retry-After")
	if r.Method != http.MethodOptions {
		return false
	}
	h.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, DELETE")
	h.Set("Access-Control-Allow-Headers", "Content-Type, X-Mira-CSRF, X-Mira-Protocol, Range, If-Range, If-None-Match, Last-Event-ID")
	h.Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
	return true
}

func reservedCookie(field string) bool {
	name, _, _ := strings.Cut(field, "=")
	return strings.HasPrefix(strings.TrimSpace(name), foundation.SharedCookiePrefix)
}

// A domain cookie can reach a preview host even from a parent installation.
// Preserve application cookies verbatim, including duplicates.
func stripConsoleCookies(r *http.Request) {
	headers := r.Header.Values("Cookie")
	r.Header.Del("Cookie")
	for _, header := range headers {
		parts := strings.Split(header, ";")
		kept := parts[:0]
		for _, p := range parts {
			if !reservedCookie(p) {
				kept = append(kept, p)
			}
		}
		if len(kept) > 0 {
			r.Header.Add("Cookie", strings.TrimSpace(strings.Join(kept, ";")))
		}
	}
}

func protectConsoleCookies(response *http.Response) error {
	values := response.Header.Values("Set-Cookie")
	response.Header.Del("Set-Cookie")
	for _, v := range values {
		if !reservedCookie(v) {
			response.Header.Add("Set-Cookie", v)
		}
	}
	return nil
}
