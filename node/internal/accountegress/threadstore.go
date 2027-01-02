// Codex uses its ordinary HTTP storage adapter against this gateway-local origin.
// The runtime's bearer names a live lease. Only the owner of the lease supplies
// the actual Server address, Node credential and execution binding.
package accountegress

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/netutil"
)

const storeHost = "threadstore.mira.invalid"
const StoreEndpoint = "http://" + storeHost

type StoreBinding struct {
	Endpoint   string `json:"-"`
	Credential string `json:"-"`
	StoreID    string
	RuntimeID  string
}

type storeRoute struct {
	StoreBinding
	account string
}

type storeRelay struct {
	mu     sync.RWMutex
	routes map[string]storeRoute
}

var storeName = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,128}$`)

func (s *storeRelay) grant(account string, binding StoreBinding) (string, func(), error) {
	u, err := url.Parse(binding.Endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || binding.Credential == "" || !storeName.MatchString(binding.StoreID) || binding.StoreID == "." || binding.StoreID == ".." || !accountIDPattern.MatchString(binding.RuntimeID) || !accountIDPattern.MatchString(account) {
		return "", nil, errors.New("invalid Codex ThreadStore binding")
	}
	key := rand.Text()
	s.mu.Lock()
	if s.routes == nil {
		s.routes = make(map[string]storeRoute)
	}
	s.routes[key] = storeRoute{binding, account}
	s.mu.Unlock()
	return key, func() { s.mu.Lock(); delete(s.routes, key); s.mu.Unlock() }, nil
}

func storeOperation(method, path string) bool {
	if path == "" {
		return method == "GET"
	}
	switch path {
	case "/commits", "/agent-graph":
		return method == "POST"
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) < 2 || !accountIDPattern.MatchString(parts[1]) {
		return false
	}
	switch parts[0] {
	case "threads":
		return len(parts) == 3 && parts[2] == "history" && method == "GET"
	case "history-uploads":
		return len(parts) == 2 && (method == "POST" || method == "PUT") || len(parts) == 3 && parts[2] == "seal" && method == "POST"
	}
	return false
}

var storeTransport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConnsPerHost = 16
	t.ResponseHeaderTimeout = 2 * time.Minute
	return t
}()

func (s *storeRelay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.RLock()
	route, valid := s.routes[token]
	s.mu.RUnlock()
	if !ok || !valid {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	path := r.URL.EscapedPath()
	suffix, ok := strings.CutPrefix(path, "/v2/stores/"+route.StoreID)
	if r.Host != storeHost && r.Host != storeHost+":80" || !ok || suffix != "" && !strings.HasPrefix(suffix, "/") || !storeOperation(r.Method, suffix) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	target, _ := url.Parse(route.Endpoint)
	target.Path = strings.TrimRight(target.Path, "/") + path
	target.RawPath = ""
	target.RawQuery = r.URL.RawQuery
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	req.ContentLength = r.ContentLength
	for _, key := range []string{"Content-Type", "X-Mira-Accounts-Version", "X-Mira-Thread-Scope", "X-Codex-Version", "X-Codex-Operation-Id"} {
		if v := r.Header.Get(key); v != "" {
			req.Header.Set(key, v)
		}
	}
	req.Header.Set("Authorization", "Bearer "+route.Credential)
	req.Header.Set("X-Mira-Codex-Account", route.account)
	req.Header.Set("X-Mira-Codex-Runtime", route.RuntimeID)
	resp, err := storeTransport.RoundTrip(req)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	for _, key := range []string{"Content-Type", "Content-Length", "Retry-After"} {
		if v := resp.Header.Get(key); v != "" {
			w.Header().Set(key, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if _, err = io.Copy(w, resp.Body); err != nil {
		panic(http.ErrAbortHandler)
	}
}

// The reserved gateway route can reach only this HTTP handler, regardless of
// the request path, Host supplied by the engine or upstream proxy status.
func (s *storeRelay) listen(ctx context.Context, reserved ReservedPorts) (int, error) {
	ln, err := reserved.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 32 << 10}
	go func() {
		stop := context.AfterFunc(ctx, func() { srv.Close() })
		defer stop()
		_ = srv.Serve(netutil.LimitListener(ln, 256))
	}()
	return ln.Addr().(*net.TCPAddr).Port, nil
}
