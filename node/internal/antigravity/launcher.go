package antigravity

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ssine/mira/node/internal/hostlock"
)

// LocalAccount contains display metadata only.
type LocalAccount struct{ ID, Home, AuthType, Model, Problem string }

func (m *Manager) LocalAccounts() ([]LocalAccount, error) {
	entries, err := os.ReadDir(m.accounts)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var result []LocalAccount
	for _, entry := range entries {
		if !entry.IsDir() || !uuid.MatchString(entry.Name()) {
			continue
		}
		id := entry.Name()
		a, err := m.read(id)
		if os.IsNotExist(err) {
			continue
		}
		item := LocalAccount{ID: id, Home: m.launchHome(id, a.AuthType), AuthType: a.AuthType, Model: a.Model}
		switch {
		case err != nil:
			item.Problem = "invalid Antigravity account"
		case a.AuthType == "google":
			info, err := os.Stat(filepath.Join(m.profile(id), tokenFile))
			if !a.LoggedIn || err != nil || !info.Mode().IsRegular() {
				item.Problem = "not logged in"
			}
		case a.AuthType == "api_key":
			if a.APIKey == "" {
				item.Problem = "no API key"
			}
		default:
			item.Problem = "unknown authentication type"
		}
		result = append(result, item)
	}
	return result, nil
}

func (m *Manager) launchHome(id, auth string) string {
	suffix := "cli-google"
	if auth == "api_key" {
		suffix = "cli-gemini"
	}
	return filepath.Join(m.accounts, id, suffix)
}

// The CLI and the managed OAuth synchronizer must see the same token even
// when either atomically replaces its file. Link the directory, not the file.
func ensureNativeProfile(native, profile string) error {
	verify := func() bool {
		a, err := os.Stat(native)
		if err != nil {
			return false
		}
		b, err := os.Stat(profile)
		return err == nil && os.SameFile(a, b)
	}
	if verify() {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(native), 0700); err != nil {
		return err
	}
	err := os.Symlink(profile, native)
	if err != nil && runtime.GOOS == "windows" && !verify() {
		// A junction is available to ordinary Windows users without Developer Mode.
		shell := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		cmd := exec.Command(shell, "-NoProfile", "-NonInteractive", "-Command", "$ErrorActionPreference='Stop'; New-Item -ItemType Junction -Path $env:MIRA_LINK_PATH -Target $env:MIRA_LINK_TARGET | Out-Null")
		cmd.Env = append(os.Environ(), "MIRA_LINK_PATH="+native, "MIRA_LINK_TARGET="+profile)
		err = cmd.Run()
	}
	if verify() {
		return nil
	}
	if err != nil {
		return fmt.Errorf("prepare Antigravity native profile: %w", err)
	}
	return errors.New("Antigravity native profile points to a different account")
}

func (m *Manager) RunLocal(ctx context.Context, id string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if !Supported() {
		return errors.New("Antigravity is unavailable on this platform")
	}
	a, err := m.read(id)
	if err != nil {
		return err
	}
	if (a.AuthType != "google" || !a.LoggedIn) && (a.AuthType != "api_key" || a.APIKey == "") {
		return errors.New("Antigravity account is not configured")
	}
	binary, err := m.install(ctx)
	if err != nil {
		return err
	}
	proxy, release, err := m.egress.Acquire(id)
	if err != nil {
		return fmt.Errorf("Antigravity account egress: %w", err)
	}
	defer release()
	home := m.launchHome(id, a.AuthType)
	native := filepath.Join(home, ".gemini", "antigravity-cli")
	env := accountEnv(home, proxy)
	if a.AuthType == "google" {
		if err := ensureNativeProfile(native, m.profile(id)); err != nil {
			return err
		}
		if len(args) > 0 && args[0] == "usage" {
			gate, err := hostlock.Acquire(ctx, filepath.Join(m.profile(id), "refresh.lock"), 27*time.Second)
			if err != nil {
				return err
			}
			defer gate.Close()
		} else if !localInfo(args) {
			if err := m.refreshLocalLogin(ctx, id, binary, env); err != nil {
				return err
			}
		}
	} else {
		if err := os.MkdirAll(native, 0700); err != nil {
			return err
		}
		if err := prepareAPISettings(native); err != nil {
			return err
		}
		env = append(env, "GEMINI_API_KEY="+a.APIKey)
		if a.BaseURL != "" {
			env = append(env, "GOOGLE_GEMINI_BASE_URL="+a.BaseURL)
		}
	}
	if a.Model != "" && !localInfo(args) && (len(args) == 0 || strings.HasPrefix(args[0], "-")) {
		hasModel := false
		for _, arg := range args {
			if arg == "--model" || strings.HasPrefix(arg, "--model=") {
				hasModel = true
				break
			}
		}
		if !hasModel {
			args = append([]string{"--model", a.Model}, args...)
		}
	}
	cmd := exec.Command(binary, args...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	releaseGuard, err := m.egress.BindCommand(id, cmd, stderr)
	if err != nil {
		return err
	}
	defer releaseGuard()
	return cmd.Run()
}

// Google's help/version paths can be used without refreshing a subscription.
func localInfo(args []string) bool {
	if len(args) == 0 {
		return false
	}
	return args[0] == "--help" || args[0] == "-h" || args[0] == "help" || args[0] == "--version"
}

func prepareAPISettings(native string) error {
	file := filepath.Join(native, "settings.json")
	// Link a fully written file into place without clobbering a simultaneous
	// launcher or settings already saved by the native TUI.
	if _, err := os.Stat(file); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := os.CreateTemp(native, ".settings-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString("{\"modelProvider\":\"gemini\"}\n")
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	err = os.Link(f.Name(), file)
	if os.IsExist(err) {
		return nil
	}
	return err
}
