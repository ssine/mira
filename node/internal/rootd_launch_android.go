//go:build android

package node

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"
)

type rootdLaunchCommand struct {
	Cmd     string   `json:"cmd"`
	ID      int      `json:"id,omitempty"`
	Program string   `json:"program,omitempty"`
	Argv    []string `json:"argv,omitempty"`
	Env     []string `json:"env,omitempty"`
	Cwd     string   `json:"cwd,omitempty"`
	IO      string   `json:"io,omitempty"`
	Data    string   `json:"data,omitempty"`
}

type rootdLaunchEvent struct {
	Event  string `json:"event"`
	ID     int    `json:"id,omitempty"`
	Stream string `json:"stream,omitempty"`
	Data   string `json:"data,omitempty"`
	Code   int    `json:"code,omitempty"`
	Error  string `json:"error,omitempty"`
}

// runAndroidRootdLaunch is the shell-side rootd client. It is intentionally a
// Mira role rather than a separately packaged helper: the ADB shell worker can
// execute this same immutable native image, while the app-UID Node never needs
// access to the shell-domain abstract socket.
func runAndroidRootdLaunch(ctx context.Context, args []string, _ io.Reader) error {
	if os.Getuid() != 2000 || os.Geteuid() != 2000 {
		return errors.New("Android rootd launcher requires UID 2000")
	}
	flags := flag.NewFlagSet("android-rootd-launch", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	bootstrapFile := flags.String("bootstrap-file", "", "worker bootstrap JSON")
	if err := flags.Parse(args[1:]); err != nil || *bootstrapFile == "" || flags.NArg() != 0 {
		return errors.New("invalid rootd launcher arguments")
	}
	bootstrap, err := os.ReadFile(*bootstrapFile)
	if err != nil {
		return fmt.Errorf("read worker bootstrap: %w", err)
	}
	_ = os.Remove(*bootstrapFile)
	if len(bootstrap) == 0 || len(bootstrap) > 64<<10 {
		return errors.New("invalid worker bootstrap size")
	}

	conn, err := net.DialTimeout("unix", "@mira-rootd", 3*time.Second)
	if err != nil {
		return fmt.Errorf("connect rootd: %w", err)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	reader := bufio.NewReader(conn)
	token, err := os.ReadFile("/data/local/tmp/mira-rootd.token")
	if err != nil {
		return fmt.Errorf("read rootd token: %w", err)
	}
	if _, err := fmt.Fprintf(conn, "AUTH %s\n", strings.TrimSpace(string(token))); err != nil {
		return fmt.Errorf("authenticate rootd: %w", err)
	}
	line, err := reader.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "OK" {
		return errors.New("rootd authentication failed")
	}
	encoder := json.NewEncoder(conn)
	decoder := json.NewDecoder(reader)
	if err := encoder.Encode(rootdLaunchCommand{
		Cmd:     "spawn",
		Program: os.Args[0],
		Argv:    []string{"android-root-worker"},
		Env: []string{
			"PATH=/system/bin:/system/xbin:/vendor/bin:/data/local/tmp",
			"ANDROID_ROOT=/system",
			"ANDROID_DATA=/data",
			"HOME=/data/local/tmp",
			"TMPDIR=/data/local/tmp",
		},
		Cwd: "/",
		IO:  "pipe",
	}); err != nil {
		return fmt.Errorf("spawn root worker: %w", err)
	}
	var id int
	for id == 0 {
		var event rootdLaunchEvent
		if err := decoder.Decode(&event); err != nil {
			return fmt.Errorf("rootd spawn response: %w", err)
		}
		switch event.Event {
		case "spawned":
			id = event.ID
		case "error":
			return errors.New(event.Error)
		}
	}
	if err := encoder.Encode(rootdLaunchCommand{
		Cmd:  "write",
		ID:   id,
		Data: base64.StdEncoding.EncodeToString(bootstrap),
	}); err != nil {
		return fmt.Errorf("send worker bootstrap: %w", err)
	}
	for {
		var event rootdLaunchEvent
		if err := decoder.Decode(&event); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("rootd connection: %w", err)
		}
		switch event.Event {
		case "data":
			data, err := base64.StdEncoding.DecodeString(event.Data)
			if err != nil {
				return fmt.Errorf("rootd data: %w", err)
			}
			if event.Stream == "stderr" {
				_, _ = os.Stderr.Write(data)
			} else {
				_, _ = os.Stdout.Write(data)
			}
		case "exit":
			if event.ID == id {
				if event.Code != 0 {
					return fmt.Errorf("root worker exited with code %d", event.Code)
				}
				return nil
			}
		case "error":
			return errors.New(event.Error)
		}
	}
}
