package androidshell

import (
	"bufio"
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pgaskin/go-adb/adb/adbpair"
	"github.com/pgaskin/go-adb/adb/adbproto/atransport"
	"github.com/pgaskin/go-adb/adb/adbtcpip"
	adbexec "github.com/pgaskin/go-adb/adblib/adbexec/v2"
)

const KeyFile = "mira-adb.key"

var errInvalidKey = errors.New("invalid local ADB key")
var errLaunchUnconfirmed = errors.New("ADB launcher completion unconfirmed")

type Endpoint struct {
	Port int `json:"port"`
	// Optional address of this device's Wi-Fi interface. Java selects it
	// from LinkProperties, never from remote capability arguments or DNS.
	IP string `json:"ip"`
}

func (e Endpoint) dial(ctx context.Context) (net.Conn, error) {
	if e.Port < 1024 || e.Port > 65535 {
		return nil, errors.New("invalid debugging port")
	}
	dialer := net.Dialer{Timeout: 2 * time.Second}
	connect := func(ip string) (net.Conn, error) {
		return dialer.DialContext(ctx, "tcp4", net.JoinHostPort(ip, strconv.Itoa(e.Port)))
	}
	conn, err := connect("127.0.0.1")
	if err == nil || e.IP == "" {
		return conn, err
	}
	// Some versions bind the pairing service only to the Wi-Fi address.
	// A local bind verifies that the address is still ours before dialing.
	ip := net.ParseIP(e.IP).To4()
	if ip == nil || !ip.IsGlobalUnicast() {
		return nil, errors.New("invalid local address")
	}
	dialer.LocalAddr = &net.TCPAddr{IP: ip}
	return connect(ip.String())
}

// Refuse legacy AUTH and unencrypted CNXN. adbtcpip otherwise supports both.
type wirelessConn struct {
	net.Conn
	reader  *bufio.Reader
	checked bool
}

func (c *wirelessConn) Read(p []byte) (int, error) {
	if !c.checked {
		prefix, err := c.reader.Peek(4)
		if err != nil {
			return 0, err
		}
		if string(prefix) != "STLS" {
			return 0, errors.New("wireless ADB requires STLS")
		}
		c.checked = true
	}
	return c.reader.Read(p)
}

func loadKey(dir string) (*rsa.PrivateKey, error) {
	data, err := os.ReadFile(filepath.Join(dir, KeyFile))
	if err != nil {
		return nil, err
	}
	key, err := x509.ParsePKCS1PrivateKey(data)
	if err != nil {
		return nil, errInvalidKey
	}
	return key, nil
}

func pair(ctx context.Context, dir string, ep Endpoint, code string) error {
	if len(code) != 6 || strings.Trim(code, "0123456789") != "" {
		return errors.New("invalid pairing code")
	}
	key, err := loadKey(dir)
	if os.IsNotExist(err) || errors.Is(err, errInvalidKey) {
		key, err = rsa.GenerateKey(rand.Reader, 2048)
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	conn, err := ep.dial(ctx)
	if err != nil {
		return err
	}
	client := adbpair.Client{Key: key, Name: "Mira@Android"}
	if _, err = client.Pair(ctx, conn, code); err != nil {
		return err
	}
	// This directory is the APK's no_backup directory. Publish only after
	// successful pairing. A failed attempt never replaces a working key.
	f, err := os.CreateTemp(dir, ".adb-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(x509.MarshalPKCS1PrivateKey(key)); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), filepath.Join(dir, KeyFile))
}

func launchADB(ctx context.Context, ep Endpoint, key *rsa.PrivateKey, image string, boot Bootstrap) error {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	dialer := adbtcpip.Dialer{
		Config: &atransport.Config{Keys: []crypto.Signer{key}, MaxStreams: 1, MaxQueuedPackets: 16, WriteTimeout: 5 * time.Second},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := ep.dial(ctx)
			if err != nil {
				return nil, err
			}
			return &wirelessConn{Conn: conn, reader: bufio.NewReader(conn)}, nil
		},
	}
	transport, err := dialer.Connect(ctx, fmt.Sprintf("127.0.0.1:%d", ep.Port))
	if err != nil {
		return err
	}
	defer transport.Close()
	payload, err := json.Marshal(boot)
	if err != nil {
		return err
	}
	// Only the fixed APK binary and role appear in the command line.
	cmd := adbexec.CommandContext(ctx, transport, image, "android-shell-launch")
	cmd.Stdin = bytes.NewReader(payload)
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := cmd.Wait(); err != nil {
		// Switching off Wireless debugging can lose the shell-v2 exit packet
		// after the child has already detached. Only its local proof counts.
		return errLaunchUnconfirmed
	}
	return nil
}
