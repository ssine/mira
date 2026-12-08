package node

import (
	"path/filepath"

	"github.com/pelletier/go-toml/v2"
)

// Launcher defaults applied only when plaintext/non-official compatibility mode
// is enabled (default for custom API providers, disabled for official OpenAI
// accounts so their prompts, tools and retry cadence match upstream Codex).
const (
	codexDefaultSubagentOverride  = "agents.max_threads=1000"
	codexPlaintextEnableOverride  = "features.mira_plaintext_context=true"
	codexPlaintextDisableOverride = "features.mira_plaintext_context=false"
)

// resolveCodexPlaintextContext returns whether Mira's plaintext context and
// third-party gateway compatibility mode should be enabled for an account.
// When explicit is nil, non-OpenAI custom API providers default to true and
// official OpenAI accounts default to false.
func resolveCodexPlaintextContext(providerID string, explicit *bool) bool {
	if explicit != nil {
		return *explicit
	}
	return providerID != "" && providerID != "openai"
}

// codexAccountConfigPlaintextEnabled checks whether an account's local
// config.toml explicitly enables features.mira_plaintext_context.
func codexAccountConfigPlaintextEnabled(codexHome string) bool {
	if codexHome == "" {
		return false
	}
	data, err := readAccountFile(filepath.Join(codexHome, "config.toml"))
	if err != nil {
		return false
	}
	var parsed struct {
		Features map[string]any `toml:"features"`
	}
	if toml.Unmarshal(data, &parsed) != nil {
		return false
	}
	enabled, _ := parsed.Features["mira_plaintext_context"].(bool)
	return enabled
}

// codexLauncherDefaultOverrides returns early -c defaults that precede explicit
// Server/local/CLI overrides so user arguments retain precedence.
func codexLauncherDefaultOverrides(providerID, codexHome string, explicit *bool) ([]string, bool) {
	enabled := resolveCodexPlaintextContext(providerID, explicit)
	if enabled {
		return []string{codexPlaintextEnableOverride, codexDefaultSubagentOverride}, true
	}
	if explicit != nil && !*explicit && codexAccountConfigPlaintextEnabled(codexHome) {
		return []string{codexPlaintextDisableOverride}, false
	}
	return nil, false
}
