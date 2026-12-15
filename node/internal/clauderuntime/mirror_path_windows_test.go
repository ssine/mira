package clauderuntime

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsMirrorAliases(t *testing.T) {
	long := `C:\Users\Runner Name\Account directory\projects`
	short := `C:\Users\RUNNER~1\ACCOUN~1\projects`
	label := mirrorDOSPath(`\\?\C:\Users\RUNNER~1\Account directory\projects\proj\session.jsonl`)
	if rel, err := mirrorAliasRel(long, short, label); err != nil || rel != `proj\session.jsonl` {
		t.Fatal(rel, err)
	}
	for _, other := range []string{`C:\Users\RUNNER~2\Account directory\projects\proj\session.jsonl`, `C:\Users\RUNNER~1\ACCOUN~1\projects-other\proj\session.jsonl`} {
		if _, err := mirrorAliasRel(long, short, other); err == nil {
			t.Fatal("unrelated root accepted")
		}
	}
	// The label may refer to a file already removed by the CLI.
	projects := filepath.Join(t.TempDir(), "projects")
	if err := os.Mkdir(projects, 0700); err != nil {
		t.Fatal(err)
	}
	if rel, err := physicalMirrorRel(projects, filepath.Join(projects, "proj", "missing.jsonl")); err != nil || rel != `proj\missing.jsonl` {
		t.Fatal(rel, err)
	}
}
