package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/ssine/mira/node/internal/androidshell"
	"github.com/ssine/mira/node/internal/privilegedworker"
)

func newShellBackend(r *capabilityRuntime) (shellBackend, error) {
	if r.bridge == nil || os.Geteuid() < 10000 || !filepath.IsAbs(r.configuration.IdentityFile) {
		return nil, errors.New("shell mode requires the Mira Android app")
	}
	image, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return &androidshell.Manager{
		Directory: filepath.Dir(r.configuration.IdentityFile), Image: image, Roots: r.roots,
		Bridge: func(ctx context.Context, state, proof string) (androidshell.Settings, error) {
			var s androidshell.Settings
			reply, err := r.bridge.call(ctx, "/v1/shell", map[string]string{"state": state, "proof": proof})
			if err != nil {
				return s, err
			}
			data, err := json.Marshal(reply)
			if err != nil {
				return s, err
			}
			err = json.Unmarshal(data, &s)
			return s, err
		},
	}, nil
}

// Both roles use the APK's immutable native image. They never read the
// Node config, open its credential or connect to the control server.
func runAndroidShell(ctx context.Context, args []string, stdin io.Reader) error {
	if os.Getuid() != 2000 || os.Geteuid() != 2000 || len(args) != 1 {
		return errors.New("Android shell role requires UID 2000")
	}
	var boot androidshell.Bootstrap
	if err := json.NewDecoder(io.LimitReader(stdin, 64<<10)).Decode(&boot); err != nil || boot.Port < 1 || boot.Port > 65535 || boot.AppID == "" || boot.Secret == [32]byte{} || len(boot.Roots) == 0 {
		return errors.New("invalid shell launch request")
	}
	if args[0] == "android-shell-launch" {
		// Detach from adbd's controlling session and every shell-v2 fd. The
		// parent must finish sending stdin before reporting success to ADB.
		image, err := os.Executable()
		if err != nil {
			return err
		}
		rd, wr, err := os.Pipe()
		if err != nil {
			return err
		}
		defer rd.Close()
		defer wr.Close()
		child := exec.Command(image, "android-shell-worker")
		child.Stdin = rd
		child.Dir = "/"
		child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := child.Start(); err != nil {
			return err
		}
		rd.Close()
		if err := json.NewEncoder(wr).Encode(boot); err != nil {
			_ = child.Process.Kill()
			_ = child.Wait()
			return err
		}
		return child.Process.Release()
	}
	// Leave the exhausted pipe on fd 0. No later socket should become stdin.
	r, err := newCapabilityRuntime(config{AllowedRoots: boot.Roots})
	if err != nil {
		return err
	}
	defer r.close()
	handler := &shellHandler{runtime: r}
	defer handler.shutdown()
	return androidshell.Serve(ctx, boot, func(ctx context.Context, proof string) error {
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		// Only a digest crosses the Binder call, never a bearer secret.
		cmd := exec.CommandContext(ctx, "/system/bin/content", "call", "--uri", "content://"+boot.AppID+".shellproof",
			"--user", strconv.Itoa(boot.User), "--method", "confirm", "--arg", proof)
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("confirm shell identity: %w", err)
		}
		return nil
	}, handler)
}

// runAndroidRootWorker is the UID 0 side of the rootd bridge. It receives the
// one-shot loopback secret over the rootd pipe, then serves the same bounded
// capability handler used by the ADB shell worker. It deliberately never loads
// the Node configuration or connects to Mira Server.
func runAndroidRootWorker(ctx context.Context, args []string, stdin io.Reader) error {
	if os.Getuid() != 0 || os.Geteuid() != 0 || len(args) != 1 {
		return errors.New("Android root worker role requires UID 0")
	}
	var boot privilegedworker.Bootstrap
	if err := json.NewDecoder(io.LimitReader(stdin, 64<<10)).Decode(&boot); err != nil ||
		boot.Port < 1 || boot.Port > 65535 || boot.Secret == [32]byte{} || len(boot.Roots) == 0 {
		return errors.New("invalid root worker launch request")
	}
	r, err := newCapabilityRuntime(config{AllowedRoots: boot.Roots})
	if err != nil {
		return err
	}
	defer r.close()
	handler := &shellHandler{runtime: r}
	defer handler.shutdown()
	return privilegedworker.Serve(ctx, boot, handler)
}
