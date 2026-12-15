package clauderuntime

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestNativePackageDownloadsOnlyAuthenticatedExecutableAndNotice(t *testing.T) {
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tr := tar.NewWriter(gz)
	for _, item := range []struct{ name, data string }{{"package/" + cliName(), "native CLI"}, {"package/LICENSE.md", "upstream license"}, {"../outside", "unexpected member"}} {
		if err := tr.WriteHeader(&tar.Header{Name: item.name, Size: int64(len(item.data)), Mode: 0644}); err != nil {
			t.Fatal(err)
		}
		if _, err := tr.Write([]byte(item.data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(archive.Bytes()) }))
	defer server.Close()
	hash := sha512.Sum512(archive.Bytes())
	asset := nativeArchive{URL: server.URL, Integrity: "sha512-" + base64.StdEncoding.EncodeToString(hash[:])}
	stage := filepath.Join(t.TempDir(), "stage")
	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	if err := fetchCLI(t.Context(), server.Client(), asset, stage, cliName()); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{cliName(): "native CLI", "LICENSE.md": "upstream license"} {
		got, err := os.ReadFile(filepath.Join(stage, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s %q %v", name, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(stage, "..", "outside")); !os.IsNotExist(err) {
		t.Fatalf("unexpected file outside stage: %v", err)
	}
	hash[0] ^= 1
	asset.Integrity = "sha512-" + base64.StdEncoding.EncodeToString(hash[:])
	rejected := t.TempDir()
	if err := fetchCLI(t.Context(), server.Client(), asset, rejected, cliName()); err == nil {
		t.Fatal("accepted mismatched digest")
	}
	items, err := os.ReadDir(rejected)
	if err != nil || len(items) != 0 {
		t.Fatalf("unverified contents left in staging: %v %v", items, err)
	}
}

// Opt in to fetching the production pin on a clean host. A canceled context
// on the second launch proves the verified package is reusable offline.
func TestPrepareOfficialClaudeFromCleanCache(t *testing.T) {
	if os.Getenv("MIRA_TEST_DOWNLOAD_CLAUDE") != "1" {
		t.Skip("opt-in official package download")
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("MIRA_NODE_CLAUDE_BINARY", "")
	dir := t.TempDir()
	path, err := PrepareLocalExecutable(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = checkVersion(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(filepath.Dir(path), "LICENSE.md")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if cached, err := PrepareLocalExecutable(ctx, dir); err != nil || cached != path {
		t.Fatalf("offline prepare %q %v", cached, err)
	}
}
