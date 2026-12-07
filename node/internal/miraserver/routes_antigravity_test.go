package miraserver

import (
	"strings"
	"testing"
)

func TestAntigravityInstructions(t *testing.T) {
	runtime := "MIRA_CLI_INSTRUCTIONS_V1_BEGIN\ncli\nMIRA_CLI_INSTRUCTIONS_V1_END\nMIRA_NODE_DEVELOPER_INSTRUCTIONS_V1_BEGIN\nSHARED_NODE_INSTRUCTION_MARKER\nMIRA_NODE_DEVELOPER_INSTRUCTIONS_V1_END"
	combined := antigravityInstructions(runtime)

	miraIdx := strings.Index(combined, strings.SplitN(antigravityMiraInstructions, "\n", 2)[0])
	cliIdx := strings.Index(combined, "MIRA_CLI_INSTRUCTIONS_V1_BEGIN")
	devIdx := strings.Index(combined, "SHARED_NODE_INSTRUCTION_MARKER")
	if miraIdx != 0 || cliIdx < 0 || devIdx < 0 || !(miraIdx < cliIdx && cliIdx < devIdx) {
		t.Fatalf("expected Mira instructions before CLI and Developer instructions: %q", combined)
	}
	if !strings.Contains(combined, "\n\nMIRA_CLI_INSTRUCTIONS_V1_BEGIN") {
		t.Fatalf("expected clean paragraph break before runtime instructions: %q", combined)
	}
	for _, want := range []string{
		"in the language of the user's latest message",
		"When a request needs tools",
		"without stopping to wait for the user",
		"meaningful milestones",
		"split parallel tool batches",
		"unverified guesses",
	} {
		if !strings.Contains(combined, want) {
			t.Fatalf("antigravity instructions missing %q: %s", want, combined)
		}
	}
	if strings.Contains(combined, "every several tool calls") {
		t.Fatalf("antigravity instructions must not impose a tool-count cadence: %s", combined)
	}
	if strings.Contains(combined, "home_nodes") {
		t.Fatalf("antigravity instructions must not reference removed home_nodes MCP: %s", combined)
	}

	// Leading newline from empty CLI block + Developer instructions file only.
	devOnly := antigravityInstructions("\nMIRA_NODE_DEVELOPER_INSTRUCTIONS_V1_BEGIN\nnode\nMIRA_NODE_DEVELOPER_INSTRUCTIONS_V1_END")
	if !strings.Contains(devOnly, "\n\nMIRA_NODE_DEVELOPER_INSTRUCTIONS_V1_BEGIN") || strings.Contains(devOnly, "\n\n\n") {
		t.Fatalf("unexpected spacing for dev-only runtime instructions: %q", devOnly)
	}

	// Empty runtime instructions.
	if empty := antigravityInstructions("\n"); empty != strings.TrimRight(antigravityMiraInstructions, "\n") {
		t.Fatalf("unexpected empty-runtime instructions: %q", empty)
	}
}
