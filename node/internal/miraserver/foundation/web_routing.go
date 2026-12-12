package foundation

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// The first origin is the ordinary entry point, the second is the direct
// entry. Only server configuration can grant credentialed cross-origin access.
type WebRouting struct {
	CookieDomain string   `json:"cookieDomain"`
	Origins      []string `json:"origins"`
}

func parseWebRouting(raw string, secure bool, previewDomain string, previews []PreviewIngress) (WebRouting, error) {
	var c WebRouting
	if raw == "" {
		return c, nil
	}
	invalid := func(reason string) (WebRouting, error) {
		return WebRouting{}, fmt.Errorf("MIRA_NODE_WEB_ROUTING: %s", reason)
	}
	if !secure || len(raw) > 8192 || json.Unmarshal([]byte(raw), &c) != nil || len(c.Origins) != 2 {
		return invalid("requires secure cookies, cookieDomain and two HTTPS origins")
	}
	c.CookieDomain = strings.ToLower(c.CookieDomain)
	site, err := publicsuffix.EffectiveTLDPlusOne(c.CookieDomain)
	if err != nil || net.ParseIP(c.CookieDomain) != nil {
		return invalid("expected a private DNS suffix below a public suffix")
	}
	for _, label := range strings.Split(c.CookieDomain, ".") {
		if !dnsLabel.MatchString(label) {
			return invalid("invalid cookie domain")
		}
	}
	reserved := []string{previewDomain}
	for _, p := range previews {
		u, _ := url.Parse(p.PreviewOrigin)
		reserved = append(reserved, u.Hostname())
	}
	for i, value := range c.Origins {
		origin, err := NormalizeHTTPOrigin(value)
		if err != nil || !strings.HasPrefix(origin, "https://") {
			return invalid("invalid HTTPS origin")
		}
		u, _ := url.Parse(origin)
		host := u.Hostname()
		if net.ParseIP(host) != nil || (host != c.CookieDomain && !strings.HasSuffix(host, "."+c.CookieDomain)) {
			return invalid("origin outside cookie domain")
		}
		if hostnameSite, err := publicsuffix.EffectiveTLDPlusOne(host); err != nil || hostnameSite != site {
			return invalid("both origins must be same-site")
		}
		for _, suffix := range reserved {
			if suffix != "" && (host == suffix || strings.HasSuffix(host, "."+suffix)) {
				return invalid("a preview host cannot be a console")
			}
		}
		c.Origins[i] = origin
	}
	if c.Origins[0] == c.Origins[1] {
		return invalid("duplicate origin")
	}
	a, _ := url.Parse(c.Origins[0])
	b, _ := url.Parse(c.Origins[1])
	common := a.Hostname()
	for common != b.Hostname() && !strings.HasSuffix(b.Hostname(), "."+common) {
		_, common, _ = strings.Cut(common, ".")
	}
	if common != c.CookieDomain {
		return invalid("use the narrowest common cookie domain")
	}
	return c, nil
}

func (c WebRouting) Allows(origin string) bool { return slices.Contains(c.Origins, origin) }

func (c WebRouting) Target(r *http.Request, trustProxy bool) bool {
	if len(c.Origins) == 0 {
		return false
	}
	if r.TLS == nil && (!trustProxy || strings.TrimSpace(strings.SplitN(r.Header.Get("X-Forwarded-Proto"), ",", 2)[0]) != "https") {
		return false
	}
	return c.Allows("https://" + strings.ToLower(r.Host))
}

// Scope names by deployment so a nested installation can coexist with
// its parent's shared cookie.
const SharedCookiePrefix = "__Secure-mira_session_"
