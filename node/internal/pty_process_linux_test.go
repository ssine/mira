//go:build linux && !android

package node

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestNativePTYResizeWithoutScript(t *testing.T) {
	stty, err := exec.LookPath("stty")
	if err != nil {
		t.Fatal(err)
	}
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	var output outputBuffer
	script := "\"$1\" size; IFS= read -r input; \"$1\" size; echo \"[$2] $input\""
	p, err := startPTYProcess(shell, []string{"-c", script, "sh", stty, "a b;'literal"}, t.TempDir(), 24, 80, &output)
	if err != nil {
		t.Fatal(err)
	}
	defer p.terminate()
	until := time.Now().Add(5 * time.Second)
	contents := func() string {
		output.mu.Lock()
		defer output.mu.Unlock()
		var s strings.Builder
		for _, v := range output.chunks {
			s.WriteString(v.Text)
		}
		return s.String()
	}
	for !strings.Contains(contents(), "24 80") {
		if time.Now().After(until) {
			t.Fatal(contents())
		}
		time.Sleep(time.Millisecond)
	}
	if err = p.resize(120, 37); err != nil {
		t.Fatal(err)
	}
	if _, err = io.WriteString(p.stdin, "终端\n"); err != nil {
		t.Fatal(err)
	}
	if code, _, err := p.wait(); err != nil || code != 0 {
		t.Fatalf("exit %d %v", code, err)
	}
	if got := contents(); !strings.Contains(got, "37 120") || !strings.Contains(got, "[a b;'literal] 终端") {
		t.Fatal(got)
	}
}

func TestLinuxSystemProcessListWithoutPS(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	list, err := systemProcessList(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	value := list.(map[string]any)
	if value["format"] != "ps" {
		t.Fatal(value["format"])
	}
	pid := strconv.Itoa(os.Getpid())
	for _, line := range strings.Split(value["output"].(string), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 8 && fields[0] == pid {
			return
		}
	}
	t.Fatalf("process list omitted the test executable %s", filepath.Base(os.Args[0]))
}
