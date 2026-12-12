package channel

import (
	"net/http/httptest"
	"testing"

	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

func TestRoutedBrowserOrigin(t *testing.T) {
	const main = "https://beta.example.test"
	const direct = "https://direct.beta.example.test:24443"
	c := &Channel{webRouting: foundation.WebRouting{Origins: []string{main, direct}}}
	for _, target := range []string{main, direct, "https://alias.beta.example.test"} {
		for _, origin := range []string{main, direct, "https://preview.beta.example.test", "", "null"} {
			r := httptest.NewRequest("GET", target+"/v1/nodes/id/app-server", nil)
			r.Header.Set("Origin", origin)
			want := (target == main || target == direct) && (origin == main || origin == direct)
			if c.allowedBrowserOrigin(r) != want {
				t.Fatalf("target %s origin %s", target, origin)
			}
			if (&Channel{}).allowedBrowserOrigin(r) != (target == origin) {
				t.Fatal("single-origin behavior changed")
			}
		}
	}
}
