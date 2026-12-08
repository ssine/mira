//go:build !windows

package node

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMiraCodexUsesRemoteStoreAndNodeCredential(t *testing.T) {
	directory := t.TempDir()
	binary := filepath.Join(directory, "mira-codex")
	argumentsFile := filepath.Join(directory, "arguments")
	tokenFile := filepath.Join(directory, "token")
	script := `#!/bin/sh
case "$*" in
  *"features list"*) exit 0 ;;
esac
printf '%s\n' "$@" > "$MIRA_TEST_ARGUMENTS"
printf '%s' "$MIRA_NODE_TOKEN" > "$MIRA_TEST_TOKEN"
`
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_BINARY", binary)
	t.Setenv("MIRA_CODEX_STORE_ID", "test-store")
	t.Setenv("MIRA_TEST_ARGUMENTS", argumentsFile)
	t.Setenv("MIRA_TEST_TOKEN", tokenFile)
	client := &cliClient{identity: &persistedNodeState{
		ServerURL: "https://mira.example.test", Token: "node-secret",
	}}
	identityFile := filepath.Join(directory, "identity.json")
	// Official OpenAI account omits plaintext/subagent overrides by default.
	officialLaunch := codexLaunch{client: client, identityFile: identityFile, account: localCodexAccount{
		Enabled: true, Legacy: true, CodexHome: filepath.Join(directory, "codex-home"),
	}}
	if err := runCodexAccount(context.Background(), officialLaunch, []string{"--version"}, bytes.NewReader(nil), &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	arguments, err := os.ReadFile(argumentsFile)
	if err != nil {
		t.Fatal(err)
	}
	joined := string(arguments)
	for _, expected := range []string{
		`experimental_thread_store.type="remote_http"`,
		`experimental_thread_store.endpoint="https://mira.example.test"`,
		`experimental_thread_store.store_id="test-store"`,
		`approval_policy="never"`,
		`sandbox_mode="danger-full-access"`,
		"--version",
	} {
		if !strings.Contains(joined, expected) {
			t.Fatalf("Codex arguments omitted %q: %s", expected, joined)
		}
	}
	for _, forbidden := range []string{codexPlaintextEnableOverride, codexDefaultSubagentOverride} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("official OpenAI launch unexpectedly included %q: %s", forbidden, joined)
		}
	}
	token, err := os.ReadFile(tokenFile)
	if err != nil || string(token) != "node-secret" {
		t.Fatalf("Codex did not inherit the Node credential: %q, %v", token, err)
	}
	// When plaintext compatibility mode is enabled, launcher defaults precede explicit user overrides.
	compatLaunch := codexLaunch{client: client, identityFile: identityFile, account: localCodexAccount{
		Enabled: true, Legacy: true, CodexHome: filepath.Join(directory, "codex-home"),
		PlaintextContext: boolPtr(true),
	}}
	for _, override := range []string{"agents.max_threads=200", "agents.max_concurrent_threads_per_session=200"} {
		if err := runCodexAccount(context.Background(), compatLaunch, []string{"-c", override, "--version"}, bytes.NewReader(nil), &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		arguments, err := os.ReadFile(argumentsFile)
		if err != nil {
			t.Fatal(err)
		}
		joined := string(arguments)
		if !strings.Contains(joined, codexPlaintextEnableOverride) {
			t.Fatalf("compat launch omitted %q: %s", codexPlaintextEnableOverride, joined)
		}
		defaultIndex, explicitIndex := strings.Index(joined, "agents.max_threads=1000"), strings.Index(joined, override)
		if defaultIndex < 0 || explicitIndex <= defaultIndex {
			t.Fatalf("explicit subagent limit must follow the launcher default: %s", joined)
		}
	}
}
