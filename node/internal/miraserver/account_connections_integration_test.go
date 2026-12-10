package miraserver

import (
	"strings"
	"testing"
	"time"

	"github.com/ssine/mira/node/internal/accountegress"
)

func TestAccountConnectionHistoryPermissionsAndRetries(t *testing.T) {
	f := newClaudeFixture(t)
	create := func(name string) string {
		return f.call("POST", "/v1/claude/accounts", map[string]any{"nodeId": f.nodeID, "name": name})["nodeAccountId"].(string)
	}
	a, b := create("History A"), create("History B")
	now := time.Now().UTC()
	c := accountegress.Connection{ID: strings.Repeat("1", 64), Account: a, Start: now, End: now, Scope: "guard-denied", Transport: "tcp", Role: "engine", Source: "dns", Address: "192.0.2.10", Candidates: []string{"fixture.example"}, Error: "guard_denied", Port: 443}
	headers := map[string]string{"Cookie": "", "Authorization": "Bearer " + f.token}
	put := "/v1/nodes/" + f.nodeID + "/account-connections/" + a
	get := "/v1/accounts/claude/" + a + "/connections"
	for i := 0; i < 2; i++ {
		status, raw := f.request("POST", put, map[string]any{"records": []any{c}}, headers)
		if status != 200 {
			t.Fatalf("ingest %d %s", status, raw)
		}
	}
	if got := len(f.call("GET", get+"?target=fIxTuRe&scope=guard-denied&node="+f.nodeID, nil)["records"].([]any)); got != 1 {
		t.Fatalf("filtered events = %d", got)
	}
	if got := len(f.call("GET", "/v1/accounts/claude/"+b+"/connections", nil)["records"].([]any)); got != 0 {
		t.Fatal("other account history disclosed")
	}
	if status, _ := f.request("GET", get, nil, headers); status == 200 {
		t.Fatal("Node read administrator history")
	}
	c.Account = b
	if status, _ := f.request("POST", put, map[string]any{"records": []any{c}}, headers); status != 400 {
		t.Fatalf("cross-account batch = %d", status)
	}
}
