//go:build !windows && !android

package node

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

func ptyBackendName() string { return "unix-pty" }

func startPTYProcess(commandName string, args []string, cwd string, rows, cols int, output *outputBuffer) (*ptyProcessHandle, error) {
	if !filepath.IsAbs(commandName) && strings.ContainsRune(commandName, '/') {
		commandName = filepath.Join(cwd, commandName)
	}
	command := exec.Command(commandName, args...)
	command.Dir = cwd
	command.Env = append(os.Environ(), "TERM=xterm-256color", "LINES="+strconv.Itoa(rows), "COLUMNS="+strconv.Itoa(cols))
	master, slave, err := pty.Open()
	if err != nil {
		return nil, err
	}
	defer slave.Close()
	defer master.Close()
	if err := pty.Setsize(master, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)}); err != nil {
		return nil, err
	}

	// Register a nonblocking descriptor with Go's poller so closing a session
	// interrupts both a sleeping reader and a blocked input writer.
	fd, err := unix.FcntlInt(master.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if err = unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return nil, err
	}
	terminal := os.NewFile(uintptr(fd), "mira-pty")
	command.Stdin, command.Stdout, command.Stderr = slave, slave, slave
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := command.Start(); err != nil {
		terminal.Close()
		return nil, err
	}
	drained, exited := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(drained)
		_, err := io.Copy(streamWriter{buffer: output, stream: "stdout"}, terminal)
		// Linux reports EIO when the last slave closes.
		if err != nil && !errors.Is(err, syscall.EIO) && !errors.Is(err, os.ErrClosed) {
			output.push("error", err.Error())
		}
	}()
	var stopOnce sync.Once
	return &ptyProcessHandle{
		process: command.Process, stdin: terminal, backend: ptyBackendName(),
		resize: func(cols, rows int) error {
			raw, err := terminal.SyscallConn()
			if err != nil {
				return err
			}
			var resizeErr error
			err = raw.Control(func(fd uintptr) {
				resizeErr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(rows), Col: uint16(cols)})
			})
			return errors.Join(err, resizeErr)
		},
		wait: func() (int, string, error) {
			err := command.Wait()
			close(exited)
			select {
			case <-drained:
			case <-time.After(2 * time.Second):
			}
			_ = terminal.Close()
			<-drained
			return command.ProcessState.ExitCode(), processExitSignal(err), err
		},
		terminate: func() error {
			// Closing the controlling terminal hangs up its foreground job.
			stopOnce.Do(func() {
				_ = command.Process.Signal(syscall.SIGTERM)
				_ = terminal.Close()
				go func() {
					select {
					case <-exited:
					case <-time.After(2 * time.Second):
						_ = command.Process.Kill()
					}
				}()
			})
			return nil
		},
	}, nil
}
