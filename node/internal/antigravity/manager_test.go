package antigravity

import (
	"context"
	"os"
	"slices"
	"testing"
)

func TestLoginDisablesNativeAutoUpdate(t *testing.T) {
	t.Setenv("AGY_CLI_DISABLE_AUTO_UPDATE", "false")
	env := accountEnv(t.TempDir(), nil)
	if !slices.Contains(env, "AGY_CLI_DISABLE_AUTO_UPDATE=true") || slices.Contains(env, "AGY_CLI_DISABLE_AUTO_UPDATE=false") {
		t.Fatal("login must disable the native updater")
	}
}

func TestReconcileFencesLateStartAcrossRuntimeRestart(t *testing.T) {
	const turn = "12345678-1234-4123-8123-123456789abc"
	root := t.TempDir()
	probe := func(m *Manager, runtime, expected string) {
		t.Helper()
		result, err := m.Call(context.Background(), map[string]any{"action": "reconcile", "turn": turn, "runtimeId": runtime})
		if err != nil || result.(map[string]string)["state"] != expected {
			t.Fatalf("expected %q, got %v (%v)", expected, result, err)
		}
	}
	first := New(root, nil)
	first.running[turn] = &process{}
	probe(first, first.runtimeID, "running")
	delete(first.running, turn)
	probe(first, first.runtimeID, "stopped")
	if err := first.markTurn(turn, true); !os.IsExist(err) {
		t.Fatalf("delayed start was not fenced: %v", err)
	}
	next := New(root, nil)
	defer next.Close()
	probe(next, first.runtimeID, "unknown")
	first.Close()
	probe(next, first.runtimeID, "stopped")
}
