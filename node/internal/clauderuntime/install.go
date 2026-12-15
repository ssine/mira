package clauderuntime

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	_ "embed"
	"encoding/base64"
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

	"github.com/ssine/mira/node/internal/hostlock"
	"github.com/ssine/mira/node/internal/procgroup"
)

//go:embed native-releases.json
var manifestBytes []byte

type nativeArchive struct{ URL, Integrity string }

type nativeRelease struct {
	PackageVersion string                   `json:"packageVersion"`
	CLIVersion     string                   `json:"cliVersion"`
	Platforms      map[string]nativeArchive `json:"platforms"`
}

var pinned = func() nativeRelease {
	var release nativeRelease
	if err := json.Unmarshal(manifestBytes, &release); err != nil {
		panic(err)
	}
	return release
}()

func nativePlatform() string {
	platform := sdkPlatform()
	if runtime.GOOS == "linux" {
		loaders, _ := filepath.Glob("/lib/ld-musl-*.so.1")
		if len(loaders) > 0 {
			// Machines may have both C libraries; the glibc build works on
			// hosts with the standard interpreter for this architecture.
			glibc := map[string]string{"amd64": "/lib64/ld-linux-x86-64.so.2", "arm64": "/lib/ld-linux-aarch64.so.1"}
			if _, err := os.Stat(glibc[runtime.GOARCH]); err != nil {
				platform += "-musl"
			}
		}
	}
	return platform
}

func cliName() string {
	if runtime.GOOS == "windows" {
		return "claude.exe"
	}
	return "claude"
}
func existingBinary(path string) string {
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		return path
	}
	return ""
}
func nativeCacheDir(root string) string {
	return filepath.Join(root, pinned.CLIVersion+"-"+pinned.PackageVersion+"-"+nativePlatform())
}

// preparedBinary accepts a committed native package or a compatible SDK cache
// from before the native worker was introduced.
func preparedBinary(dir string) (string, error) {
	if binary := os.Getenv("MIRA_NODE_CLAUDE_BINARY"); binary != "" {
		path, err := exec.LookPath(binary)
		if err != nil {
			return "", err
		}
		return filepath.Abs(path)
	}
	if dir != "" {
		if path := existingBinary(filepath.Join(dir, cliName())); path != "" {
			return path, nil
		}
		if path := sdkExecutable(dir); path != "" {
			return path, nil
		}
	}
	return "", errors.New("Claude Code executable is unavailable; prepare the runtime first")
}

func checkVersion(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Env = append(os.Environ(), "DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
	procgroup.Configure(cmd)
	cmd.Cancel = func() error { procgroup.Kill(cmd); return nil }
	cmd.WaitDelay = 2 * time.Second
	result := &boundedOutput{limit: 4096}
	cmd.Stdout = result
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("check Claude Code version: %w", err)
	}
	version := strings.Fields(string(result.Bytes()))
	if len(version) == 0 || version[0] != pinned.CLIVersion {
		return fmt.Errorf("managed Claude requires Claude Code %s", pinned.CLIVersion)
	}
	return nil
}

func workerCommandFor(ctx context.Context, dir string, env []string, args ...string) *exec.Cmd {
	image, err := os.Executable()
	cmd := exec.CommandContext(ctx, image, append([]string{"claude-worker"}, args...)...)
	if err != nil {
		cmd.Err = err
	}
	binary, err := preparedBinary(dir)
	if err != nil {
		cmd.Err = err
	}
	if env == nil {
		env = os.Environ()
	}
	cmd.Env = append(env, "MIRA_NODE_CLAUDE_BINARY="+binary, "DISABLE_AUTOUPDATER=1")
	cmd.Dir = dir
	procgroup.Configure(cmd)
	return cmd
}

// Preserve the existing offline launcher's explicit and locally installed
// choices. A clean installation prepares exactly the managed version.
func PrepareLocalExecutable(ctx context.Context, identityDir string) (string, error) {
	if path, err := LocalExecutable(identityDir); err == nil {
		return path, nil
	}
	dir, err := preparePinned(ctx, filepath.Join(identityDir, "runtimes", "claude"))
	if err != nil {
		return "", err
	}
	return preparedBinary(dir)
}

func preparePinned(ctx context.Context, root string) (string, error) {
	if runtime.GOOS == "android" {
		return "", errors.New("Claude Code is unavailable on Android")
	}
	if os.Getenv("MIRA_NODE_CLAUDE_BINARY") != "" {
		path, err := preparedBinary("")
		if err != nil {
			return "", err
		}
		if err = checkVersion(ctx, path); err != nil {
			return "", err
		}
		return filepath.Dir(path), nil
	}
	archive, ok := pinned.Platforms[nativePlatform()]
	if !ok {
		return "", fmt.Errorf("no pinned Claude Code package for %s", nativePlatform())
	}
	target := nativeCacheDir(root)
	if existingBinary(filepath.Join(target, cliName())) != "" {
		return target, nil
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	lock, err := hostlock.Acquire(ctx, filepath.Join(root, ".prepare-native.lock"), 10*time.Minute)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if existingBinary(filepath.Join(target, cliName())) != "" {
		return target, nil
	}
	// Previous Mira versions already verified the platform tarball through
	// npm. Reuse its exact native executable for offline upgrades.
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		if _, err := os.Stat(filepath.Join(dir, "ready")); err != nil {
			continue
		}
		if path := pinnedLegacyBinary(dir); path != "" && checkVersion(ctx, path) == nil {
			return dir, nil
		}
	}
	stage, err := os.MkdirTemp(root, ".prepare-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	if err = fetchCLI(ctx, &http.Client{Timeout: 8 * time.Minute}, archive, stage, cliName()); err != nil {
		return "", err
	}
	if err = checkVersion(ctx, filepath.Join(stage, cliName())); err != nil {
		return "", err
	}
	if err = os.Rename(stage, target); err != nil {
		return "", err
	}
	return target, nil
}

const maxNativePackage = 512 << 20

func fetchCLI(ctx context.Context, client *http.Client, archive nativeArchive, stage, name string) error {
	expected, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(archive.Integrity, "sha512-"))
	if !strings.HasPrefix(archive.Integrity, "sha512-") || err != nil || len(expected) != sha512.Size {
		return errors.New("invalid Claude package SHA-512")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, archive.URL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download Claude Code: HTTP %d", resp.StatusCode)
	}
	// Verify the compressed package before feeding any bytes to the extractor.
	f, err := os.CreateTemp(stage, ".archive-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	hash := sha512.New()
	size, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(resp.Body, maxNativePackage+1))
	if err != nil {
		return err
	}
	if size > maxNativePackage || !bytes.Equal(hash.Sum(nil), expected) {
		return errors.New("Claude package size or SHA-512 mismatch")
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	found := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Name != "package/"+name && h.Name != "package/LICENSE.md" {
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size <= 0 || h.Size > maxNativePackage {
			return errors.New("invalid Claude package member")
		}
		mode := os.FileMode(0600)
		if h.Name == "package/"+name {
			mode = 0700
			found = true
		}
		out, err := os.OpenFile(filepath.Join(stage, filepath.Base(h.Name)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		_, err = io.CopyN(out, tr, h.Size)
		if err = errors.Join(err, out.Close()); err != nil {
			return err
		}
	}
	if !found {
		return fmt.Errorf("Claude package missing %s", name)
	}
	return nil
}
