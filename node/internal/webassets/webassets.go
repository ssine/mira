// Package webassets serves Mira's embedded administrator console.
package webassets

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"net/http"
	"strings"
)

const contentSecurityPolicy = "default-src 'self'; script-src 'self'; worker-src 'self'; manifest-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; media-src 'self' blob:; frame-src 'self' blob:; connect-src 'self' ws: wss:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

// files contains the complete production Web UI. Third-party browser modules
// are checked in under web/vendor so serving the UI never depends on a Node.js
// installation or a runtime node_modules directory.
//
//go:embed web/* web/icons/* web/vendor/*
var files embed.FS

type assetSpec struct {
	file        string
	contentType string
}

type asset struct {
	payload     []byte
	contentType string
	etag        string
}

var specs = map[string]assetSpec{
	"/markdown.js":                   {"web/markdown.js", "text/javascript; charset=utf-8"},
	"/vendor/katex.js":               {"web/vendor/katex.js", "text/javascript; charset=utf-8"},
	"/vendor/marked-cjk-friendly.js": {"web/vendor/marked-cjk-friendly.js", "text/javascript; charset=utf-8"},

	"/file-preview.js":           {"web/file-preview.js", "text/javascript; charset=utf-8"},
	"/file-media.js":             {"web/file-media.js", "text/javascript; charset=utf-8"},
	"/vendor/metro-player.js":    {"web/vendor/metro-player.js", "text/javascript; charset=utf-8"},
	"/vendor/metro-player.css":   {"web/vendor/metro-player.css", "text/css; charset=utf-8"},
	"/file-links.js":             {"web/file-links.js", "text/javascript; charset=utf-8"},
	"/file-preview.css":          {"web/file-preview.css", "text/css; charset=utf-8"},
	"/files.html":                {"web/files.html", "text/html; charset=utf-8"},
	"/files.js":                  {"web/files.js", "text/javascript; charset=utf-8"},
	"/antigravity.js":            {"web/antigravity.js", "text/javascript; charset=utf-8"},
	"/engines.js":                {"web/engines.js", "text/javascript; charset=utf-8"},
	"/conversation-pages.js":     {"web/conversation-pages.js", "text/javascript; charset=utf-8"},
	"/claude.js":                 {"web/claude.js", "text/javascript; charset=utf-8"},
	"/trace-diagrams.js":         {"web/trace-diagrams.js", "text/javascript; charset=utf-8"},
	"/vendor/mermaid.js":         {"web/vendor/mermaid.js", "text/javascript; charset=utf-8"},
	"/":                          {"web/index.html", "text/html; charset=utf-8"},
	"/conversation-wakes.js":     {"web/conversation-wakes.js", "text/javascript; charset=utf-8"},
	"/bot-ui.js":                 {"web/bot-ui.js", "text/javascript; charset=utf-8"},
	"/bot-automations.js":        {"web/bot-automations.js", "text/javascript; charset=utf-8"},
	"/bot-inbox.js":              {"web/bot-inbox.js", "text/javascript; charset=utf-8"},
	"/bots.js":                   {"web/bots.js", "text/javascript; charset=utf-8"},
	"/bots.css":                  {"web/bots.css", "text/css; charset=utf-8"},
	"/schedules.js":              {"web/schedules.js", "text/javascript; charset=utf-8"},
	"/sites.js":                  {"web/sites.js", "text/javascript; charset=utf-8"},
	"/collaboration.js":          {"web/collaboration.js", "text/javascript; charset=utf-8"},
	"/app.js":                    {"web/app.js", "text/javascript; charset=utf-8"},
	"/endpoint-router.js":        {"web/endpoint-router.js", "text/javascript; charset=utf-8"},
	"/mira-socket.js":            {"web/mira-socket.js", "text/javascript; charset=utf-8"},
	"/thread-title.js":           {"web/thread-title.js", "text/javascript; charset=utf-8"},
	"/thread-interrupt.js":       {"web/thread-interrupt.js", "text/javascript; charset=utf-8"},
	"/thread-list.js":            {"web/thread-list.js", "text/javascript; charset=utf-8"},
	"/thread-pages.js":           {"web/thread-pages.js", "text/javascript; charset=utf-8"},
	"/thread-usage.js":           {"web/thread-usage.js", "text/javascript; charset=utf-8"},
	"/thread-model.js":           {"web/thread-model.js", "text/javascript; charset=utf-8"},
	"/account-history.js":        {"web/account-history.js", "text/javascript; charset=utf-8"},
	"/account-spend.js":          {"web/account-spend.js", "text/javascript; charset=utf-8"},
	"/account-quota.js":          {"web/account-quota.js", "text/javascript; charset=utf-8"},
	"/account-status.js":         {"web/account-status.js", "text/javascript; charset=utf-8"},
	"/account-connections.js":    {"web/account-connections.js", "text/javascript; charset=utf-8"},
	"/codex-accounts.js":         {"web/codex-accounts.js", "text/javascript; charset=utf-8"},
	"/recovery-notices.js":       {"web/recovery-notices.js", "text/javascript; charset=utf-8"},
	"/automatic-recovery.js":     {"web/automatic-recovery.js", "text/javascript; charset=utf-8"},
	"/account-recovery.js":       {"web/account-recovery.js", "text/javascript; charset=utf-8"},
	"/trace-activity.js":         {"web/trace-activity.js", "text/javascript; charset=utf-8"},
	"/history-image-cache.js":    {"web/history-image-cache.js", "text/javascript; charset=utf-8"},
	"/trace-images.js":           {"web/trace-images.js", "text/javascript; charset=utf-8"},
	"/composer-commands.js":      {"web/composer-commands.js", "text/javascript; charset=utf-8"},
	"/composer-drafts.js":        {"web/composer-drafts.js", "text/javascript; charset=utf-8"},
	"/client-cache.js":           {"web/client-cache.js", "text/javascript; charset=utf-8"},
	"/viewport-renderer.js":      {"web/viewport-renderer.js", "text/javascript; charset=utf-8"},
	"/conversation-scroll.js":    {"web/conversation-scroll.js", "text/javascript; charset=utf-8"},
	"/conversation-progress.js":  {"web/conversation-progress.js", "text/javascript; charset=utf-8"},
	"/conversation-nav.js":       {"web/conversation-nav.js", "text/javascript; charset=utf-8"},
	"/conversation-search.js":    {"web/conversation-search.js", "text/javascript; charset=utf-8"},
	"/new-conversation.js":       {"web/new-conversation.js", "text/javascript; charset=utf-8"},
	"/conversation-batches.js":   {"web/conversation-batches.js", "text/javascript; charset=utf-8"},
	"/conversation-timeline.js":  {"web/conversation-timeline.js", "text/javascript; charset=utf-8"},
	"/conversation-export.js":    {"web/conversation-export.js", "text/javascript; charset=utf-8"},
	"/theme.js":                  {"web/theme.js", "text/javascript; charset=utf-8"},
	"/styles.css":                {"web/styles.css", "text/css; charset=utf-8"},
	"/android.js":                {"web/android.js", "text/javascript; charset=utf-8"},
	"/pwa.js":                    {"web/pwa.js", "text/javascript; charset=utf-8"},
	"/service-worker.js":         {"web/service-worker.js", "text/javascript; charset=utf-8"},
	"/manifest.webmanifest":      {"web/manifest.webmanifest", "application/manifest+json; charset=utf-8"},
	"/offline.html":              {"web/offline.html", "text/html; charset=utf-8"},
	"/offline.css":               {"web/offline.css", "text/css; charset=utf-8"},
	"/offline.js":                {"web/offline.js", "text/javascript; charset=utf-8"},
	"/icons/mira.svg":            {"web/icons/mira.svg", "image/svg+xml"},
	"/icons/mira-192.png":        {"web/icons/mira-192.png", "image/png"},
	"/icons/mira-512.png":        {"web/icons/mira-512.png", "image/png"},
	"/vendor/xterm.js":           {"web/vendor/xterm.js", "text/javascript; charset=utf-8"},
	"/vendor/xterm-addon-fit.js": {"web/vendor/xterm-addon-fit.js", "text/javascript; charset=utf-8"},
	"/vendor/xterm.css":          {"web/vendor/xterm.css", "text/css; charset=utf-8"},
	"/vendor/marked.js":          {"web/vendor/marked.js", "text/javascript; charset=utf-8"},
	"/vendor/dompurify.js":       {"web/vendor/dompurify.js", "text/javascript; charset=utf-8"},
}

var assets = mustLoadAssets()

func mustLoadAssets() map[string]asset {
	loaded := make(map[string]asset, len(specs))
	for route, spec := range specs {
		payload, err := files.ReadFile(spec.file)
		if err != nil {
			panic(fmt.Sprintf("load embedded Web asset %s: %v", spec.file, err))
		}
		if route == "/service-worker.js" {
			payload = serviceWorkerWithOfflineVersion(payload)
		}
		digest := sha256.Sum256(payload)
		loaded[route] = asset{
			payload:     payload,
			contentType: spec.contentType,
			etag:        `"` + hex.EncodeToString(digest[:]) + `"`,
		}
	}
	return loaded
}

func serviceWorkerWithOfflineVersion(payload []byte) []byte {
	hash := sha256.New()
	_, _ = hash.Write(payload)
	for _, file := range []string{"web/offline.html", "web/offline.css", "web/offline.js", "web/icons/mira.svg"} {
		body, err := files.ReadFile(file)
		if err != nil {
			panic(fmt.Sprintf("load embedded service worker dependency %s: %v", file, err))
		}
		_, _ = hash.Write(body)
	}
	version := hex.EncodeToString(hash.Sum(nil))[:20]
	return bytes.Replace(payload, []byte("__MIRA_OFFLINE_VERSION__"), []byte(version), 1)
}

// Serve writes an embedded Web response and reports whether it handled the
// request. Only GET and HEAD requests for the explicit public asset set are
// handled, allowing a Server router to call Serve before its API routes.
func Serve(response http.ResponseWriter, request *http.Request) bool {
	return (*Bundle)(nil).Serve(response, request)
}

// Bundle holds immutable per-deployment console metadata and the public
// precache manifest. No request Host or other user input enters the shell.
type Bundle struct {
	assets map[string]asset
	policy string
}

func NewBundle(origins []string) *Bundle {
	if len(origins) == 0 {
		return nil
	}
	b := &Bundle{assets: maps.Clone(assets), policy: contentSecurityPolicy}
	update := func(route string, payload []byte) {
		a := b.assets[route]
		a.payload = payload
		digest := sha256.Sum256(payload)
		a.etag = `"` + hex.EncodeToString(digest[:]) + `"`
		b.assets[route] = a
	}
	targets := strings.Join(origins, " ")
	meta := `<meta name="mira-origins" content="` + html.EscapeString(targets) + `">`
	for _, route := range []string{"/", "/files.html"} {
		update(route, bytes.Replace(assets[route].payload, []byte("<head>"), []byte("<head>"+meta), 1))
	}
	b.policy = strings.Replace(b.policy, "connect-src 'self' ws: wss:", "connect-src 'self' "+targets+" "+strings.ReplaceAll(targets, "https://", "wss://"), 1)
	for _, directive := range []string{"img-src", "media-src", "frame-src"} {
		b.policy = strings.Replace(b.policy, directive+" 'self'", directive+" 'self' "+targets, 1)
	}
	integrity := map[string]string{}
	for route, a := range b.assets {
		if route == "/service-worker.js" {
			continue
		}
		digest := sha256.Sum256(a.payload)
		integrity[route] = "sha256-" + base64.StdEncoding.EncodeToString(digest[:])
	}
	manifest, _ := json.Marshal(integrity)
	worker := bytes.Replace(assets["/service-worker.js"].payload, []byte("null /* SHELL_MANIFEST */"), manifest, 1)
	digest := sha256.Sum256(append([]byte(b.policy), worker...))
	update("/service-worker.js", bytes.Replace(worker, []byte("__SHELL_VERSION__"), []byte(hex.EncodeToString(digest[:])), 1))
	return b
}

func (b *Bundle) Serve(response http.ResponseWriter, request *http.Request) bool {
	entries, policy := assets, contentSecurityPolicy
	if b != nil {
		entries, policy = b.assets, b.policy
	}
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		return false
	}
	entry, ok := entries[request.URL.EscapedPath()]
	if !ok {
		return false
	}

	header := response.Header()
	header.Set("Content-Type", entry.contentType)
	header.Set("Cache-Control", "no-cache")
	header.Set("ETag", entry.etag)
	header.Set("Content-Security-Policy", policy)
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	if request.URL.EscapedPath() == "/service-worker.js" {
		header.Set("Service-Worker-Allowed", "/")
	}

	if matchesETag(request.Header.Get("If-None-Match"), entry.etag) {
		response.WriteHeader(http.StatusNotModified)
		return true
	}
	header.Set("Content-Length", fmt.Sprintf("%d", len(entry.payload)))
	response.WriteHeader(http.StatusOK)
	if request.Method != http.MethodHead {
		_, _ = response.Write(entry.payload)
	}
	return true
}

func matchesETag(header string, etag string) bool {
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimSpace(candidate)
		candidate = strings.TrimPrefix(candidate, "W/")
		if candidate == "*" || candidate == etag {
			return true
		}
	}
	return false
}

// NewHandler returns a standalone handler for the administrator console.
// Unknown paths and non-GET methods receive the standard HTTP 404 response.
func NewHandler() http.Handler {
	return Wrap(http.NotFoundHandler())
}

// Wrap serves embedded Web assets before delegating all other requests to next.
func Wrap(next http.Handler) http.Handler {
	if next == nil {
		next = http.NotFoundHandler()
	}
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if !Serve(response, request) {
			next.ServeHTTP(response, request)
		}
	})
}
