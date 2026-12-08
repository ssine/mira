package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func boolPtr(v bool) *bool { return &v }

func TestAppServerPlaintextAndSubagentDefaultsByProvider(t *testing.T) {
	// Official OpenAI accounts receive zero Mira plaintext or subagent overrides by default.
	officialHome := t.TempDir()
	manager := newAppServerManager(config{ConfigOverrides: []string{`model="gpt-5.4"`}})
	resolved, err := manager.resolveRuntimeConfig(manager.effectiveDesired(desiredAppServer{
		CodexHome:       officialHome,
		ConfigOverrides: []string{`model="gpt-5.5"`},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if resolved.plaintextContext {
		t.Fatalf("official OpenAI account enabled plaintextContext by default: %#v", resolved)
	}
	if !reflect.DeepEqual(resolved.configOverrides, []string{`model="gpt-5.5"`, `model="gpt-5.4"`}) {
		t.Fatalf("official OpenAI overrides = %v", resolved.configOverrides)
	}

	// Explicitly opting an official account in enables both defaults ahead of user overrides.
	optedIn, err := manager.resolveRuntimeConfig(manager.effectiveDesired(desiredAppServer{
		CodexHome:        officialHome,
		PlaintextContext: boolPtr(true),
		ConfigOverrides:  []string{"agents.max_threads=300"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	wantOptedIn := []string{
		codexPlaintextEnableOverride,
		codexDefaultSubagentOverride,
		"agents.max_threads=300",
		`model="gpt-5.4"`,
	}
	if !optedIn.plaintextContext || !reflect.DeepEqual(optedIn.configOverrides, wantOptedIn) {
		t.Fatalf("opted-in official overrides = (%v, %v), want (true, %v)", optedIn.plaintextContext, optedIn.configOverrides, wantOptedIn)
	}

	// Custom API providers default to plaintext mode with launcher defaults before user overrides.
	for _, key := range []string{"agents.max_threads", "agents.max_concurrent_threads_per_session"} {
		t.Run(key, func(t *testing.T) {
			identityFile := filepath.Join(t.TempDir(), "identity.json")
			cfg := config{
				IdentityFile:    identityFile,
				CodexAccountID:  testAccountBinding,
				ConfigOverrides: []string{key + "=200"},
			}
			customManager := newAppServerManager(cfg)
			if _, err := customManager.configureAccount(json.RawMessage(`{"provider":{"id":"custom","baseUrl":"https://provider.example.test/v1"},"apiKey":"synthetic-key"}`)); err != nil {
				t.Fatal(err)
			}
			desired := desiredAppServer{ConfigOverrides: []string{key + "=300"}}
			effective := customManager.effectiveDesired(desired)
			customResolved, err := customManager.resolveRuntimeConfig(effective)
			if err != nil {
				t.Fatal(err)
			}
			if !customResolved.plaintextContext {
				t.Fatal("custom API provider did not enable plaintextContext by default")
			}
			if len(customResolved.configOverrides) < 4 ||
				customResolved.configOverrides[0] != codexPlaintextEnableOverride ||
				customResolved.configOverrides[1] != codexDefaultSubagentOverride ||
				customResolved.configOverrides[2] != key+"=300" ||
				customResolved.configOverrides[3] != key+"=200" {
				t.Fatalf("custom provider override order = %v", customResolved.configOverrides)
			}
			if !reflect.DeepEqual(desired.ConfigOverrides, []string{key + "=300"}) {
				t.Fatal("resolving defaults mutated desired state")
			}

			// Explicitly turning plaintextContext off disables both Mira defaults on a custom provider.
			disabled, err := customManager.resolveRuntimeConfig(customManager.effectiveDesired(desiredAppServer{
				PlaintextContext: boolPtr(false),
			}))
			if err != nil {
				t.Fatal(err)
			}
			if disabled.plaintextContext {
				t.Fatal("explicit plaintextContext=false was ignored on custom provider")
			}
			for _, override := range disabled.configOverrides {
				if override == codexPlaintextEnableOverride || override == codexDefaultSubagentOverride {
					t.Fatalf("disabled custom provider still injected %q: %v", override, disabled.configOverrides)
				}
			}
		})
	}

	// Explicit plaintextContext=false overrides features.mira_plaintext_context=true in config.toml.
	tomlHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(tomlHome, "config.toml"), []byte("[features]\nmira_plaintext_context = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	overrideOff, err := newAppServerManager(config{}).resolveRuntimeConfig(desiredAppServer{
		CodexHome:        tomlHome,
		PlaintextContext: boolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if overrideOff.plaintextContext || !reflect.DeepEqual(overrideOff.configOverrides, []string{codexPlaintextDisableOverride}) {
		t.Fatalf("explicit false must override config.toml: (%v, %v)", overrideOff.plaintextContext, overrideOff.configOverrides)
	}
}

func TestSubagentLimitChangeWaitsForActiveAccount(t *testing.T) {
	if !supportsAppServer() {
		t.Skip("App Server is unsupported")
	}
	binary := filepath.Join(t.TempDir(), "codex")
	installation := codexInstallation{Path: binary, AppServerSupported: true}
	current := &appServerInstance{
		codex: installation, done: make(chan struct{}),
		configOverrides: []string{"agents.max_threads=100"},
	}
	manager := newAppServerManager(config{})
	manager.installations = []codexInstallation{installation}
	manager.instance = current
	manager.activeThreads = map[string]bool{"active-thread": true}
	err := manager.reconcile(context.Background(), desiredAppServer{Running: true, CodexPath: binary, CodexHome: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "配置变更等待账号空闲") {
		t.Fatalf("changing the subagent limit must wait for active tasks: %v", err)
	}
	if manager.instance != current || channelClosed(current.done) {
		t.Fatal("configuration change replaced the active account process")
	}
}
