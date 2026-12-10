//go:build !android

package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ssine/mira/node/internal/hostlock"
)

type oauthTokenView struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	Expiry       string `json:"expiry"`
}

func parseOAuthToken(raw []byte) (oauthTokenView, error) {
	var doc struct {
		Token *oauthTokenView `json:"token"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.Token == nil || doc.Token.AccessToken == "" {
		// Keep private token bytes out of diagnostics.
		return oauthTokenView{}, errors.New("Invalid Antigravity Google login")
	}
	return *doc.Token, nil
}

func parseExpiryMillis(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UnixMilli(), true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UnixMilli(), true
	}
	return 0, false
}

func atomicReplaceFile(file string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	staging := file + "." + randomUUIDv4()
	f, err := os.OpenFile(staging, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(staging)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(staging)
		return err
	}
	if err := os.Rename(staging, file); err != nil {
		_ = os.Remove(staging)
		return err
	}
	return nil
}

// googleLoginSync serializes per-account OAuth token comparison and atomic
// replacement across concurrent workers using OS-released file locks.
type googleLoginSync struct {
	mu          sync.Mutex
	profileDir  string
	accountPath string
	localPath   string
	baseline    []byte
	retired     map[string]bool
	stopCh      chan struct{}
	doneCh      chan struct{}
	closed      bool
}

func newGoogleLoginSync(profileDir, nativeDir string) (*googleLoginSync, error) {
	g := &googleLoginSync{
		profileDir:  profileDir,
		accountPath: filepath.Join(profileDir, tokenFile),
		localPath:   filepath.Join(nativeDir, tokenFile),
		retired:     map[string]bool{},
		stopCh:      make(chan struct{}),
		doneCh:      make(chan struct{}),
	}
	if err := g.Sync(); err != nil {
		close(g.doneCh)
		return nil, err
	}
	go func() {
		defer close(g.doneCh)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-g.stopCh:
				return
			case <-ticker.C:
				_ = g.Sync()
			}
		}
	}()
	return g, nil
}

func (g *googleLoginSync) Sync() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	lock, err := hostlock.Acquire(context.Background(), filepath.Join(g.profileDir, "login.lock"), 5*time.Second)
	if err != nil {
		return err
	}
	defer lock.Close()

	current, err := os.ReadFile(g.accountPath)
	if err != nil {
		return err
	}
	if len(g.baseline) == 0 {
		if _, err := parseOAuthToken(current); err != nil {
			return err
		}
		if err := atomicReplaceFile(g.localPath, current); err != nil {
			return err
		}
		g.baseline = append([]byte(nil), current...)
		return nil
	}
	candidate, err := os.ReadFile(g.localPath)
	if err != nil {
		return err
	}
	if bytes.Equal(current, candidate) {
		g.baseline = append([]byte(nil), current...)
		return nil
	}
	original := candidate
	publish := !bytes.Equal(candidate, g.baseline)
	if publish {
		nextTok, err := parseOAuthToken(candidate)
		if err != nil {
			return err
		}
		latestTok, err := parseOAuthToken(current)
		if err != nil {
			return err
		}
		baseTok, _ := parseOAuthToken(g.baseline)
		if nextTok.RefreshToken == "" && latestTok.RefreshToken != "" {
			if baseTok.RefreshToken != latestTok.RefreshToken {
				publish = false
			}
			var doc map[string]any
			if json.Unmarshal(candidate, &doc) == nil {
				if tokMap, ok := doc["token"].(map[string]any); ok {
					tokMap["refresh_token"] = latestTok.RefreshToken
					if patched, err := json.Marshal(doc); err == nil {
						candidate = patched
						nextTok.RefreshToken = latestTok.RefreshToken
					}
				}
			}
		} else if nextTok.RefreshToken != "" && g.retired[nextTok.RefreshToken] {
			publish = false
		}
		nextExp, nextHasExp := parseExpiryMillis(nextTok.Expiry)
		latestExp, latestHasExp := parseExpiryMillis(latestTok.Expiry)
		if nextHasExp && latestHasExp && nextExp < latestExp {
			publish = false
		}
		if !bytes.Equal(g.baseline, current) {
			staleRefresh := latestTok.RefreshToken != baseTok.RefreshToken && nextTok.RefreshToken == baseTok.RefreshToken
			publish = publish && !staleRefresh && nextHasExp && latestHasExp && nextExp > latestExp
		}
	}
	winner := current
	targetPath := g.localPath
	if publish {
		winner = candidate
		targetPath = g.accountPath
	}
	prevTok, _ := parseOAuthToken(g.baseline)
	winTok, _ := parseOAuthToken(winner)
	if prevTok.RefreshToken != "" && prevTok.RefreshToken != winTok.RefreshToken {
		g.retired[prevTok.RefreshToken] = true
	}
	if err := atomicReplaceFile(targetPath, winner); err != nil {
		return err
	}
	if publish && !bytes.Equal(candidate, original) {
		if err := atomicReplaceFile(g.localPath, winner); err != nil {
			return err
		}
	}
	g.baseline = append([]byte(nil), winner...)
	return nil
}

func (g *googleLoginSync) isDue() bool {
	g.mu.Lock()
	base := append([]byte(nil), g.baseline...)
	g.mu.Unlock()
	tok, err := parseOAuthToken(base)
	if err != nil {
		return false
	}
	exp, ok := parseExpiryMillis(tok.Expiry)
	return ok && exp <= time.Now().UnixMilli()+10_000
}

func (g *googleLoginSync) RefreshExpired(ctx context.Context, refresh func() (any, error)) (any, error) {
	if !g.isDue() {
		return nil, nil
	}
	gate, err := hostlock.Acquire(ctx, filepath.Join(g.profileDir, "refresh.lock"), 27*time.Second)
	if err != nil {
		return nil, errors.New("Google login refresh is busy")
	}
	defer gate.Close()
	if err := g.Sync(); err != nil {
		return nil, err
	}
	if !g.isDue() {
		return nil, nil
	}
	val, err := refresh()
	if err != nil {
		return nil, err
	}
	if syncErr := g.Sync(); syncErr != nil {
		return nil, syncErr
	}
	return val, nil
}

func (g *googleLoginSync) Close() error {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil
	}
	g.closed = true
	close(g.stopCh)
	g.mu.Unlock()
	<-g.doneCh
	return g.Sync()
}

// Foreground processes share the canonical token file. Coordinate an expired
// startup with managed workers using the same cross-process refresh lock.
func (m *Manager) refreshLocalLogin(ctx context.Context, id, binary string, env []string) error {
	path := filepath.Join(m.profile(id), tokenFile)
	due := func() (bool, error) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return false, err
		}
		token, err := parseOAuthToken(raw)
		if err != nil {
			return false, err
		}
		expiry, known := parseExpiryMillis(token.Expiry)
		return known && expiry <= time.Now().UnixMilli()+10_000, nil
	}
	if expired, err := due(); err != nil || !expired {
		return err
	}
	gate, err := hostlock.Acquire(ctx, filepath.Join(m.profile(id), "refresh.lock"), 27*time.Second)
	if err != nil {
		return err
	}
	defer gate.Close()
	if expired, err := due(); err != nil || !expired {
		return err
	}
	_, err = readPlanUsage(ctx, binary, env, "", m.egress, id)
	if err != nil {
		// Usage reporting can be unavailable even after native OAuth renewal.
		if stillDue, checkErr := due(); checkErr == nil && !stillDue {
			return nil
		}
	}
	return err
}
