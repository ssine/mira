package accountegress

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStoreRelayPinsRouteAndStreamsIdenticalRetries(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	const runtime = "00000000-0000-4000-8000-000000000002"
	body := bytes.Repeat([]byte("x0123456789abcdef"), 1<<17)
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		b, e := io.ReadAll(r.Body)
		if e != nil || !bytes.Equal(b, body) || r.URL.RequestURI() != "/base/v2/stores/test/commits?attempt=1" || r.Header.Get("Authorization") != "Bearer fixture-parent" || r.Header.Get("X-Mira-Codex-Account") != id || r.Header.Get("X-Mira-Codex-Runtime") != runtime || r.Header.Get("X-Codex-Operation-Id") != "stable" || r.Header.Get("Cookie") != "" {
			t.Error("upstream binding, body or operation changed")
		}
		if calls == 1 {
			w.WriteHeader(503)
			return
		}
		if calls == 3 {
			http.Redirect(w, r, "https://other.example.test", 307)
			return
		}
		_, _ = w.Write(b)
	}))
	defer upstream.Close()
	var relay storeRelay
	key, release, e := relay.grant(id, StoreBinding{upstream.URL + "/base", "fixture-parent", "test", runtime})
	if e != nil {
		t.Fatal(e)
	}
	request := func(method, path, host, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, StoreEndpoint+path, bytes.NewReader(body))
		r.Host = host
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Mira-Codex-Account", runtime)
		r.Header.Set("X-Mira-Codex-Runtime", id)
		r.Header.Set("Cookie", "fixture=value")
		r.Header.Set("X-Codex-Operation-Id", "stable")
		w := httptest.NewRecorder()
		relay.ServeHTTP(w, r)
		return w
	}
	path := "/v2/stores/test/commits?attempt=1"
	for _, v := range []struct {
		method, path, host, token string
		status                    int
	}{
		{"POST", path, storeHost, "bad", 401}, {"POST", path, "mira.example.test", key, 404},
		{"GET", "/v1/nodes", storeHost, key, 404}, {"POST", "/v2/stores/other/commits", storeHost, key, 404},
		{"GET", path, storeHost, key, 404}, {"POST", "/v2/stores/test/%2e%2e/commits", storeHost, key, 404},
		{"POST", path, storeHost, key, 503}, {"POST", path, storeHost, key, 200}, {"POST", path, storeHost, key, 502},
	} {
		r := request(v.method, v.path, v.host, v.token)
		if r.Code != v.status || r.Code == 200 && !bytes.Equal(r.Body.Bytes(), body) {
			t.Fatalf("%s %s status %d, want %d", v.method, v.path, r.Code, v.status)
		}
	}
	release()
	if request("POST", path, storeHost, key).Code != 401 || calls != 3 {
		t.Fatal("released or invalid request reached upstream")
	}
}
