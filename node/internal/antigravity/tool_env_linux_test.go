//go:build linux && !android

package antigravity

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestACPToolHome(t *testing.T) {
	user := t.TempDir()
	home := filepath.Join(t.TempDir(), "private $HOME '$(false)'")
	gemini := filepath.Join(home, ".gemini")
	w := agyWorker{
		spec: workerSpec{Action: "start", Binary: "agy", Session: "test-session"},
		home: home, nativeDir: filepath.Join(gemini, "antigravity-cli"), cwd: user,
	}
	t.Setenv("HOME", user)
	t.Setenv("XDG_DATA_HOME", filepath.Join(user, "data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(user, "cache"))
	t.Setenv("MIRA_AGY_XDG_CONFIG_HOME", "stale")
	t.Setenv("MIRA_AGY_BASH_ENV", "stale")
	t.Setenv("MIRA_NODE_TOKEN", "fixture")
	for _, tc := range []struct{ name, config, init string }{
		{"unset", "", ""},
		{"empty", "", ""},
		{"custom", filepath.Join(user, "config '$(false)'"), filepath.Join(user, "bash init")},
		{"relative", filepath.Join(user, "config"), "init"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BASH_ENV", tc.init)
			t.Setenv("XDG_CONFIG_HOME", tc.config)
			if tc.name == "unset" {
				os.Unsetenv("XDG_CONFIG_HOME")
				os.Unsetenv("BASH_ENV")
			}
			if tc.init != "" {
				init := tc.init
				if !filepath.IsAbs(init) {
					init = filepath.Join(user, tc.init)
				}
				if err := os.WriteFile(init, []byte("export LOADED_FROM_INIT=$XDG_CONFIG_HOME\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			cmd, err := w.acpCommand()
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cmd.Args, []string{"agy", "acp", "--disable-telemetry", "--gemini-dir", gemini}) {
				t.Fatalf("unexpected ACP args: %q", cmd.Args)
			}
			for _, pair := range []string{"HOME=" + user, "XDG_CONFIG_HOME=" + filepath.Join(home, "config"), "AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1"} {
				if !slices.Contains(cmd.Env, pair) {
					t.Fatalf("missing ACP setting %q", pair)
				}
			}
			// Execute the pinned AGY run_command shell, including its real startup file.
			shell := exec.Command("bash", "-c", `
				set -eu
				[[ $HOME == "$1" && $XDG_DATA_HOME == "$1/data" && $XDG_CACHE_HOME == "$1/cache" ]]
				[[ $MIRA_CONVERSATION_ID == test-session && ! -v MIRA_NODE_TOKEN ]]
				[[ ! -v MIRA_AGY_BASH_ENV && ! -v MIRA_AGY_XDG_CONFIG_HOME && ! -v MIRA_AGY_BASH_INIT ]]
				if [[ $2 == unset ]]; then
					[[ ! -v XDG_CONFIG_HOME && ! -v BASH_ENV ]]
				else
					[[ $XDG_CONFIG_HOME == "$3" && $BASH_ENV == "$4" ]]
					if [[ -n "$4" ]]; then [[ $LOADED_FROM_INIT == "$3" ]]; fi
				fi
			`, "tool", user, tc.name, tc.config, tc.init)
			shell.Dir, shell.Env = cmd.Dir, cmd.Env
			if out, err := shell.CombinedOutput(); err != nil {
				t.Fatalf("tool shell: %v %s", err, out)
			}
		})
	}
}

func TestACPBackgroundOperationsKeepPrivateHome(t *testing.T) {
	w := agyWorker{home: t.TempDir(), spec: workerSpec{Binary: "agy"}}
	t.Setenv("HOME", t.TempDir())
	check := func(env []string) {
		t.Helper()
		if !slices.Contains(env, "HOME="+w.home) || !slices.Contains(env, "XDG_CONFIG_HOME="+filepath.Join(w.home, "config")) {
			t.Fatal("background operation inherited the user profile")
		}
	}
	for _, action := range []string{"title", "describe"} {
		w.spec.Action = action
		cmd, err := w.acpCommand()
		if err != nil {
			t.Fatal(err)
		}
		check(cmd.Env)
	}
	w.spec.Action = "start"
	check(w.buildChildEnv("")) // usage during OAuth refresh
}
