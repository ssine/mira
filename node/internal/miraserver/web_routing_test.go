package miraserver

import (
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ssine/mira/node/internal/miraserver/channel"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

const webMain = "https://beta.example.test"
const webDirect = "https://direct.beta.example.test:24443"

func routingConfig() Config {
	return Config{Logger: log.Default(), Foundation: foundation.Config{
		SecureCookies: true, MaxBodyBytes: foundation.DefaultMaxBodyBytes,
		WebRouting: foundation.WebRouting{CookieDomain: "beta.example.test", Origins: []string{webMain, webDirect}},
	}}
}

func TestWebRoutingOrigins(t *testing.T) {
	s := &Server{config: routingConfig()}
	for _, origin := range []string{webMain, webDirect, "https://direct.beta.example.test", "https://other.beta.example.test", "null", "http://beta.example.test"} {
		r := httptest.NewRequest("OPTIONS", webDirect+"/v1/admin/session", nil)
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		if !s.handleWebRouting(w, r) {
			t.Fatal("preflight not handled")
		}
		if origin == webMain || origin == webDirect {
			if w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != origin || w.Header().Get("Access-Control-Allow-Credentials") != "true" || !strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "X-Mira-CSRF") {
				t.Fatal("invalid preflight", origin)
			}
		} else if w.Code != 403 || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("third party accepted", origin)
		}
	}
	missing := httptest.NewRecorder()
	if !s.handleWebRouting(missing, httptest.NewRequest("POST", webMain+"/v1/admin/login", nil)) || missing.Code != 403 {
		t.Fatal("shared login requires an Origin")
	}
	for _, target := range []string{"http://beta.example.test", "https://alias.beta.example.test"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", target+"/v1/admin/login", nil)
		r.Header.Set("Origin", webMain)
		if !s.handleWebRouting(w, r) || w.Code != 403 {
			t.Fatal("untrusted login host", target)
		}
	}
	for _, path := range []string{"/", "/files.html", "/service-worker.js"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", webDirect+path, nil)
		r.Header.Set("Origin", webMain)
		if s.handleWebRouting(w, r) || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("CORS on public shell", path)
		}
	}
}

func TestWebRoutingPreviewCookies(t *testing.T) {
	r := httptest.NewRequest("GET", "https://p-site.preview.example.test/", nil)
	reserved := foundation.SharedCookiePrefix + "beta.example.test=value"
	r.Header.Add("Cookie", "a=1; "+reserved+"; a=2")
	r.Header.Add("Cookie", reserved)
	stripConsoleCookies(r)
	if got := r.Header.Values("Cookie"); len(got) != 1 || got[0] != "a=1; a=2" {
		t.Fatal("incorrect forwarded cookies")
	}
	res := &http.Response{Header: make(http.Header)}
	res.Header.Add("Set-Cookie", reserved+"; Secure")
	res.Header.Add("Set-Cookie", "a=2; HttpOnly")
	if err := protectConsoleCookies(res); err != nil {
		t.Fatal(err)
	}
	if got := res.Header.Values("Set-Cookie"); len(got) != 1 || got[0] != "a=2; HttpOnly" {
		t.Fatal("incorrect response cookies")
	}
}

func TestWebRoutingSharedSession(t *testing.T) {
	pool := accountTestDatabase(t)
	const password = "test-only-routing-password"
	if _, err := foundation.SetAdminPassword(t.Context(), pool, "admin", password); err != nil {
		t.Fatal(err)
	}
	config := routingConfig()
	routes := config.Foundation.WebRouting
	s := &Server{config: config, pool: pool, channel: &channel.Channel{},
		auth: foundation.NewAuthService(pool, foundation.AuthOptions{SecureCookies: true, CookieDomain: routes.CookieDomain})}
	request := func(method, target, origin, csrf string, status int, cookies ...*http.Cookie) *http.Response {
		t.Helper()
		r := httptest.NewRequest(method, target, strings.NewReader(`{"username":"admin","password":"`+password+`"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", origin)
		r.Header.Set("X-Mira-CSRF", csrf)
		for _, cookie := range cookies {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != status || w.Header().Get("Access-Control-Allow-Origin") != origin {
			t.Fatalf("%s %s returned %d, expected %d", method, target, w.Code, status)
		}
		return w.Result()
	}
	check := func(res *http.Response) *http.Cookie {
		t.Helper()
		cookies := res.Cookies()
		if len(cookies) != 1 {
			t.Fatal("expected one browser cookie")
		}
		c := cookies[0]
		if c.Name != foundation.SharedCookiePrefix+routes.CookieDomain || c.Domain != routes.CookieDomain || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
			t.Fatal("unexpected cookie attributes")
		}
		return c
	}
	login := check(request("POST", webDirect+"/v1/admin/login", webMain, "", 200))
	session := request("GET", webMain+"/v1/admin/session", webDirect, "", 200, login)
	if renewal := check(session); renewal.Value != login.Value || renewal.MaxAge != login.MaxAge {
		t.Fatal("renewal replaced session")
	}
	var body struct {
		CSRF string `json:"csrfToken"`
	}
	if err := json.NewDecoder(session.Body).Decode(&body); err != nil || body.CSRF == "" {
		t.Fatal("missing CSRF proof")
	}
	request("GET", webDirect+"/v1/admin/session", webMain, "", 401, login, login)
	request("POST", webDirect+"/v1/admin/logout", webMain, "", 403, login)
	logout := check(request("POST", webDirect+"/v1/admin/logout", webMain, body.CSRF, 200, login))
	if logout.MaxAge >= 0 || logout.Value != "" {
		t.Fatal("shared session not cleared")
	}
	request("GET", webMain+"/v1/admin/session", webMain, "", 401, login)
}
