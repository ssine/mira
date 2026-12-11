package miraserver

import (
	"context"
	"errors"
	"testing"
)

func TestClaudeTurnFastMode(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name         string
		body         map[string]any
		session      *bool
		allows, node bool
		choice       *bool
		enabled      bool
		status       int
	}{
		{name: "account default applies until a conversation chooses", allows: true, node: true, enabled: true},
		{name: "account without Fast Mode never enables it", body: map[string]any{"fastMode": true}, node: true, choice: &on},
		{name: "conversation choice is kept across turns", session: &off, allows: true, node: true, choice: &off},
		{name: "request turns Fast Mode off", body: map[string]any{"fastMode": false}, session: &on, allows: true, node: true, choice: &off},
		{name: "request turns Fast Mode on", body: map[string]any{"fastMode": true}, session: &off, allows: true, node: true, choice: &on, enabled: true},
		{name: "older Server clients keep the account setting on an older Node", allows: true, enabled: true},
		{name: "older Node cannot honor a per-conversation choice", body: map[string]any{"fastMode": false}, allows: true, status: 409},
		{name: "non-boolean value", body: map[string]any{"fastMode": "fast"}, allows: true, node: true, status: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			choice, enabled, err := claudeTurnFastMode(tc.body, tc.session, tc.allows, tc.node)
			if tc.status != 0 {
				var failure *HTTPError
				if !errors.As(err, &failure) || failure.Status != tc.status {
					t.Fatalf("error = %v, want HTTP %d", err, tc.status)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (choice == nil) != (tc.choice == nil) || choice != nil && *choice != *tc.choice || enabled != tc.enabled {
				t.Fatalf("choice=%v enabled=%v, want choice=%v enabled=%v", choice, enabled, tc.choice, tc.enabled)
			}
		})
	}
	if claudeServiceTier(nil) != nil || claudeServiceTier(&on) != "fast" || claudeServiceTier(&off) != "default" {
		t.Fatal("service tier must distinguish an unset choice from on and off")
	}
}

// A conversation's own choice is returned with its summary.
func TestClaudeSessionFastModeSummary(t *testing.T) {
	f := newClaudeFixture(t)
	id, _, _ := f.reserved()
	if tier := f.call("GET", "/v1/claude/conversations/"+id, nil)["serviceTier"]; tier != nil {
		t.Fatalf("unset choice: %v", tier)
	}
	for value, want := range map[bool]string{true: "fast", false: "default"} {
		if _, err := f.server.pool.Exec(context.Background(), `UPDATE mira_claude_sessions SET fast_mode=$2 WHERE session_id=$1`, id, value); err != nil {
			t.Fatal(err)
		}
		if tier := f.call("GET", "/v1/claude/conversations/"+id, nil)["serviceTier"]; tier != want {
			t.Fatalf("fast_mode=%v: serviceTier=%v, want %s", value, tier, want)
		}
	}
}
