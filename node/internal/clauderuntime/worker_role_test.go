package clauderuntime

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// The manager re-execs its current image for each native worker. Give the test
// binary the same role dispatch as the production Mira image.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "claude-worker" {
		if os.Getenv("MIRA_TEST_UNRESPONSIVE_CLAUDE_WORKER") == "1" {
			time.Sleep(time.Minute)
			os.Exit(1)
		}
		if err := RunNativeWorker(os.Args[2:], os.Stdin, os.Stdout, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}
