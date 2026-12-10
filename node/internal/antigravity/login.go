package antigravity

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ssine/mira/node/internal/installation"
	"github.com/ssine/mira/node/internal/procgroup"
)

const tokenFile = "antigravity-oauth-token"

type login struct {
	id, status, verification string
	in                       io.WriteCloser
	cancel                   context.CancelFunc
}

func (l *login) pending() bool { return l.status == "starting" || l.status == "pending" }

// The native prompt accepts an authorization code. Match pasted callback
// URLs against the redirect and state of this specific login attempt.
func googleLoginCode(value, verification string) (string, error) {
	code := strings.TrimSpace(value)
	invalid := errors.New("Invalid Google authorization code or callback")
	if code == "" || strings.ContainsAny(code, "\r\n") {
		return "", invalid
	}
	if !strings.Contains(code, "://") {
		return code, nil
	}
	callback, err := url.Parse(code)
	if err != nil {
		return "", invalid
	}
	loginURL, err := url.Parse(verification)
	if err != nil {
		return "", invalid
	}
	redirect, err := url.Parse(loginURL.Query().Get("redirect_uri"))
	if err != nil || redirect.Host == "" || callback.User != nil || callback.Scheme != redirect.Scheme || !strings.EqualFold(callback.Host, redirect.Host) || callback.Path != redirect.Path {
		return "", invalid
	}
	query := callback.Query()
	if state := loginURL.Query().Get("state"); state != "" && query.Get("state") != state {
		return "", invalid
	}
	code = query.Get("code")
	if code == "" || strings.ContainsAny(code, "\r\n") {
		return "", invalid
	}
	return code, nil
}

func (l *login) view() map[string]any {
	v := map[string]any{"sessionId": l.id, "status": l.status, "verificationUrl": l.verification}
	if l.status == "completed" {
		v["configured"] = true
	}
	return v
}
func accountEnv(home string, proxy map[string]string) []string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		upper := strings.ToUpper(k)
		if strings.HasPrefix(upper, "MIRA_") || strings.HasPrefix(upper, "GOOGLE_") || strings.HasPrefix(upper, "GEMINI_") || strings.HasPrefix(upper, "CLOUDSDK_") || strings.HasPrefix(upper, "ANTIGRAVITY_") || strings.HasPrefix(upper, "AGY_") {
			continue
		}
		env[k] = v
	}
	for k, v := range proxy {
		env[k] = v
	}
	env[disableAutoUpdate] = "true"
	for k, v := range map[string]string{"AGY_CLI_FORCE_FILE_TOKEN_STORAGE": "1", "HOME": home, "USERPROFILE": home, "APPDATA": filepath.Join(home, "config"), "LOCALAPPDATA": filepath.Join(home, "local"), "XDG_CONFIG_HOME": filepath.Join(home, "config"), "XDG_DATA_HOME": filepath.Join(home, "data"), "XDG_CACHE_HOME": filepath.Join(home, "cache")} {
		env[k] = v
	}
	var list []string
	for k, v := range env {
		list = append(list, k+"="+v)
	}
	return list
}
func (m *Manager) loginCall(id, action string, b map[string]any) (any, error) {
	a, e := m.read(id)
	if e != nil {
		return nil, e
	}
	if a.AuthType != "google" {
		return nil, errors.New("Choose a Google login account")
	}
	l := m.logins[id]
	if action == "account/logout" {
		if l != nil && l.pending() {
			return nil, errors.New("Cancel the pending login first")
		}
		if e = os.RemoveAll(filepath.Join(m.profile(id), tokenFile)); e != nil {
			return nil, e
		}
		a.LoggedIn = false
		if e = m.write(id, a); e != nil {
			return nil, e
		}
		delete(m.logins, id)
		return map[string]bool{"configured": false}, nil
	}
	if action == "account/login" {
		if l != nil && l.pending() {
			return l.view(), nil
		}
		if m.state != "ready" {
			return nil, errors.New("Prepare Antigravity first")
		}
		h, e := os.MkdirTemp(m.root, "login-")
		if e != nil {
			return nil, e
		}
		launched := false
		defer func() {
			if !launched {
				os.RemoveAll(h)
			}
		}()
		env, release, e := m.egress.Acquire(id)
		if e != nil {
			return nil, e
		}
		ctx, cancel := context.WithTimeout(m.ctx, 10*time.Minute)
		cmd := exec.CommandContext(ctx, m.binary, "acp", "--login", "--disable-telemetry")
		cmd.Dir = h
		cmd.Env = accountEnv(h, env)
		procgroup.Configure(cmd)
		cmd.Cancel = func() error { procgroup.Kill(cmd); return nil }
		cmd.WaitDelay = 2 * time.Second
		releaseGuard, e := m.egress.BindCommand(id, cmd, nil)
		if e != nil {
			cancel()
			release()
			return nil, e
		}
		defer releaseGuard()
		in, e := cmd.StdinPipe()
		if e != nil {
			cancel()
			release()
			return nil, e
		}
		out, writer := io.Pipe()
		cmd.Stdout = writer
		cmd.Stderr = writer
		if e = cmd.Start(); e != nil {
			cancel()
			release()
			out.Close()
			writer.Close()
			return nil, e
		}
		guard, err := procgroup.Guard(cmd)
		if err != nil {
			procgroup.Kill(cmd)
			_ = writer.Close()
			_ = out.Close()
			_ = cmd.Wait()
			cancel()
			release()
			return nil, err
		}
		launched = true
		l = &login{id: rand.Text(), status: "starting", in: in, cancel: cancel}
		m.logins[id] = l
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			defer os.RemoveAll(h)
			defer release()
			defer guard()
			defer cancel()
			var reader sync.WaitGroup
			reader.Add(1)
			go func() {
				defer reader.Done()
				defer out.Close()
				scanner := bufio.NewScanner(out)
				for scanner.Scan() {
					for _, field := range strings.Fields(scanner.Text()) {
						u, e := url.Parse(field)
						if e == nil && u.Scheme == "https" && u.Hostname() == "accounts.google.com" {
							m.mu.Lock()
							if l.pending() {
								l.verification = u.String()
								l.status = "pending"
							}
							m.mu.Unlock()
						}
					}
				}
			}()
			err := cmd.Wait()
			writer.Close()
			reader.Wait()
			m.mu.Lock()
			defer m.mu.Unlock()
			l.verification = ""
			if !l.pending() {
				return
			}
			if err == nil {
				// Only the account-scoped native token survives the login process.
				credential, readErr := os.ReadFile(filepath.Join(h, ".gemini", "antigravity-cli", tokenFile))
				a.LoginID = l.id
				a.LoggedIn = true
				if readErr == nil && len(credential) > 0 && (installation.OSFileSystem{}).AtomicWrite(filepath.Join(m.profile(id), tokenFile), credential, 0600) == nil && m.write(id, a) == nil {
					l.status = "completed"
					return
				}
			}
			l.status = "failed"
		}()
		return l.view(), nil
	}
	if l == nil || str(b, "sessionId") != l.id {
		return nil, errors.New("Unknown Antigravity login session")
	}
	switch action {
	case "account/login/status":
	case "account/login/cancel":
		if l.pending() {
			l.status = "cancelled"
			l.cancel()
		}
	case "account/login/complete":
		if l.status != "pending" {
			return nil, errors.New("Google login is not awaiting a code")
		}
		code, e := googleLoginCode(str(b, "code"), l.verification)
		if e != nil {
			return nil, e
		}
		if _, e = io.WriteString(l.in, code+"\n"); e != nil {
			return nil, e
		}
		_ = l.in.Close()
	default:
		return nil, errors.New("Unknown Google login operation")
	}
	return l.view(), nil
}
