package miraserver

import (
	"fmt"
	"github.com/ssine/mira/node/internal/clauderuntime"
	"os"
	"testing"
)

// An integration test Node re-execs this test image exactly as an installed
// Node re-execs Mira. Dispatch the native worker role before running tests.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "claude-worker" {
		if err := clauderuntime.RunNativeWorker(os.Args[2:], os.Stdin, os.Stdout, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}
