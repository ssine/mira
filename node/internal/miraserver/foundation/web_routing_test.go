package foundation

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebRoutingConfig(t *testing.T) {
	const raw = `{"cookieDomain":"beta.example.test","origins":["https://BETA.example.test:443/","https://direct.beta.example.test:24443"]}`
	config, err := ConfigFromLookup(func(key string) (string, bool) {
		if key == "MIRA_NODE_WEB_ROUTING" {
			return raw, true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	routes := config.WebRouting
	if !routes.Allows("https://beta.example.test") || routes.Allows("https://direct.beta.example.test") {
		t.Fatal(routes)
	}
	r := httptest.NewRequest("GET", "http://direct.beta.example.test:24443/healthz", nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	if routes.Target(r, false) || !routes.Target(r, true) {
		t.Fatal("trusted proxy check")
	}
	for _, bad := range []string{
		"{}", "null", "invalid", strings.Replace(raw, "https", "http", 1),
		strings.Replace(raw, "direct.beta", "outside", 1), strings.Replace(raw, ":24443", ":24443/foo", 1),
		strings.Replace(raw, "direct.beta.example.test:24443", "beta.example.test", 1),
		strings.Replace(raw, "beta.example.test", "example.test", 1),
		`{"cookieDomain":"com","origins":["https://a.com","https://b.com"]}`,
	} {
		if _, err := parseWebRouting(bad, true, "", nil); err == nil {
			t.Fatal("invalid configuration accepted", bad)
		}
	}
	if _, err := parseWebRouting(raw, false, "", nil); err == nil {
		t.Fatal("insecure cookie")
	}
	if _, err := parseWebRouting(raw, true, "beta.example.test", nil); err == nil {
		t.Fatal("preview suffix captured console")
	}
	if _, err := parseWebRouting(raw, true, "", []PreviewIngress{{PreviewOrigin: "https://direct.beta.example.test"}}); err == nil {
		t.Fatal("overlapping preview ingress")
	}
}
