// Package antigravity runs Google's native ACP agent on the selected Node.
package antigravity

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ssine/mira/node/internal/procgroup"
)

const Version = "1.5.25"

const disableAutoUpdate = "AGY_CLI_DISABLE_AUTO_UPDATE"

//go:embed releases.json assets/*.mjs
var files embed.FS

func platformKey() string {
	p := runtime.GOOS + "_" + runtime.GOARCH
	if runtime.GOOS == "linux" {
		matches, _ := filepath.Glob("/lib/ld-musl-*.so.1")
		if len(matches) > 0 {
			p += "_musl"
		}
	}
	return p
}
func Supported() bool {
	return runtime.GOOS != "android" && (os.Getenv("MIRA_NODE_AGY_BINARY") != "" || (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64") && (runtime.GOOS == "linux" || runtime.GOOS == "windows" || runtime.GOOS == "darwin"))
}
func nodeBinary() string {
	if p := os.Getenv("MIRA_NODE_AGY_NODE"); p != "" {
		return p
	}
	return "node"
}
func (m *Manager) install(ctx context.Context) (string, string, error) {
	if !Supported() {
		return "", "", errors.New("Antigravity unavailable for this platform")
	}
	probe := exec.CommandContext(ctx, nodeBinary(), "-e", "if(typeof require('node:sqlite').backup !== 'function' || typeof require('node:zlib').zstdCompressSync !== 'function')process.exit(1)")
	procgroup.Configure(probe)
	if e := probe.Run(); e != nil {
		return "", "", errors.New("Antigravity requires Node.js 22.16+ with node:sqlite on this Node")
	}
	if e := os.MkdirAll(m.root, 0700); e != nil {
		return "", "", e
	}
	names, _ := files.ReadDir("assets")
	hash := sha256.New()
	for _, n := range names {
		b, e := files.ReadFile("assets/" + n.Name())
		if e != nil {
			return "", "", e
		}
		hash.Write(b)
	}
	assets := filepath.Join(m.root, "worker-"+hex.EncodeToString(hash.Sum(nil))[:20])
	if _, e := os.Stat(assets); os.IsNotExist(e) {
		stage, e := os.MkdirTemp(m.root, ".worker-")
		if e != nil {
			return "", "", e
		}
		defer os.RemoveAll(stage)
		for _, n := range names {
			b, _ := files.ReadFile("assets/" + n.Name())
			if e = os.WriteFile(filepath.Join(stage, n.Name()), b, 0600); e != nil {
				return "", "", e
			}
		}
		if e = os.Rename(stage, assets); e != nil {
			return "", "", e
		}
	}
	binary := os.Getenv("MIRA_NODE_AGY_BINARY")
	if binary != "" && !filepath.IsAbs(binary) {
		return "", "", errors.New("MIRA_NODE_AGY_BINARY must be an absolute path")
	}
	if binary == "" {
		var err error
		binary, err = m.pinned(ctx)
		if err != nil {
			return "", "", err
		}
	}
	check := exec.CommandContext(ctx, binary, "--version")
	check.Env = append(check.Environ(), disableAutoUpdate+"=true")
	procgroup.Configure(check)
	out, e := check.Output()
	if e != nil || strings.TrimSpace(string(out)) != Version {
		return "", "", fmt.Errorf("Antigravity CLI %s is required", Version)
	}
	return binary, filepath.Join(assets, "worker.mjs"), nil
}
func (m *Manager) pinned(ctx context.Context) (string, error) {
	var releases map[string]struct{ URL, SHA512 string }
	data, _ := files.ReadFile("releases.json")
	if err := json.Unmarshal(data, &releases); err != nil {
		return "", err
	}
	key := platformKey()
	asset, ok := releases[key]
	if !ok {
		return "", errors.New("No pinned Antigravity download for this platform")
	}
	name := "agy"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	target := filepath.Join(m.root, Version+"-"+key, name)
	if info, e := os.Stat(target); e == nil && info.Mode().IsRegular() {
		return target, nil
	}
	stage, e := os.MkdirTemp(m.root, ".download-")
	if e != nil {
		return "", e
	}
	defer os.RemoveAll(stage)
	request, e := http.NewRequestWithContext(ctx, "GET", asset.URL, nil)
	if e != nil {
		return "", e
	}
	resp, e := (&http.Client{Timeout: 8 * time.Minute}).Do(request)
	if e != nil {
		return "", e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("Antigravity download HTTP %d", resp.StatusCode)
	}
	archive := filepath.Join(stage, "package")
	f, e := os.Create(archive)
	if e != nil {
		return "", e
	}
	h := sha512.New()
	n, e := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, 512<<20+1))
	ce := f.Close()
	if e != nil {
		return "", e
	}
	if ce != nil {
		return "", ce
	}
	if n > 512<<20 || hex.EncodeToString(h.Sum(nil)) != asset.SHA512 {
		return "", errors.New("Antigravity release checksum mismatch")
	}
	out := filepath.Join(stage, name)
	if runtime.GOOS == "windows" {
		if e = os.Rename(archive, out); e != nil {
			return "", e
		}
	} else {
		if e = extractBinary(archive, out); e != nil {
			return "", e
		}
		if e = os.Remove(archive); e != nil {
			return "", e
		}
	}
	if e = os.Rename(stage, filepath.Dir(target)); e != nil {
		return "", e
	}
	return target, nil
}
func extractBinary(archive, out string) error {
	f, e := os.Open(archive)
	if e != nil {
		return e
	}
	defer f.Close()
	g, e := gzip.NewReader(f)
	if e != nil {
		return e
	}
	defer g.Close()
	t := tar.NewReader(g)
	for {
		h, e := t.Next()
		if e != nil {
			return fmt.Errorf("read Antigravity package: %w", e)
		}
		if h.Name != "antigravity" && h.Name != "./antigravity" {
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size <= 0 || h.Size > 1<<30 {
			return errors.New("Invalid Antigravity executable")
		}
		dst, e := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
		if e != nil {
			return e
		}
		_, e = io.CopyN(dst, t, h.Size)
		c := dst.Close()
		if e != nil {
			return e
		}
		return c
	}
}
