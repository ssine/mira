package webassets

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestRoutedBundle(t *testing.T) {
	origins := []string{"https://beta.example.test", "https://direct.beta.example.test:24443"}
	b := NewBundle(origins)
	for _, path := range []string{"/", "/files.html"} {
		meta := `<meta name="mira-origins" content="` + strings.Join(origins, " ") + `">`
		if !strings.Contains(string(b.assets[path].payload), meta) || strings.Contains(string(assets[path].payload), meta) {
			t.Fatal("incorrect deployment metadata", path)
		}
	}
	if strings.Contains(b.policy, " ws: wss:") || !strings.Contains(b.policy, "wss://direct.beta.example.test:24443") || !strings.Contains(b.policy, "frame-ancestors 'none'") {
		t.Fatal("unexpected CSP", b.policy)
	}
	worker := string(b.assets["/service-worker.js"].payload)
	_, remaining, ok := strings.Cut(worker, "const shell = ")
	var manifest map[string]string
	if !ok || json.NewDecoder(strings.NewReader(remaining)).Decode(&manifest) != nil || len(manifest) != len(assets)-1 {
		t.Fatal("invalid shell manifest")
	}
	for route, entry := range b.assets {
		if route == "/service-worker.js" {
			continue
		}
		sum := sha256.Sum256(entry.payload)
		if manifest[route] != "sha256-"+base64.StdEncoding.EncodeToString(sum[:]) {
			t.Fatal("wrong integrity", route)
		}
	}
	changed := NewBundle([]string{origins[0], "https://direct.beta.example.test:24444"})
	if strings.Contains(worker, "__SHELL_VERSION__") || b.assets["/service-worker.js"].etag == changed.assets["/service-worker.js"].etag || NewBundle(nil) != nil {
		t.Fatal("version or default policy did not change as expected")
	}
}
