// Package androidshell boots a local worker over wireless debugging. ADB is
// never in the data path once the worker connects back to the Node.
package androidshell

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"golang.org/x/net/http2"
)

// Bootstrap is passed once through shell-v2 stdin, then a private pipe.
// No Node credential, ADB private key or Android bridge token crosses it.
type Bootstrap struct {
	Port   int
	AppID  string
	User   int
	Roots  []string
	Secret [32]byte
}

func (b *Bootstrap) proof(nonce [32]byte) string {
	sum := sha256.Sum256(append(b.Secret[:], nonce[:]...))
	return hex.EncodeToString(sum[:])
}

type Session struct {
	conn *http2.ClientConn
	lost chan struct{}
}

// A private, single HTTP/2 connection multiplexes cancellation, bounded control
// requests and streamed previews. No connection pool, redirects or RPC retries.
func (s *Session) Request(ctx context.Context, operation string, data json.RawMessage) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/"+operation, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	res, err := s.conn.RoundTrip(req)
	if err != nil {
		// A cancelled request alone must not restart a healthy worker.
		if state := s.conn.State(); state.Closed || state.Closing {
			select {
			case s.lost <- struct{}{}:
			default:
			}
		}
	}
	return res, err
}
func (s *Session) Close() { _ = s.conn.Close() }
func (s *Session) ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	return s.conn.Ping(ctx)
}

type launchFunc func(context.Context, Bootstrap) error
type confirmFunc func(context.Context, string) bool

func startSession(ctx context.Context, boot Bootstrap, launch launchFunc, confirm confirmFunc) (*Session, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, err
	}
	defer ln.Close()
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	boot.Port = ln.Addr().(*net.TCPAddr).Port
	rand.Read(boot.Secret[:])
	// Listen while the launcher is running. ADB teardown can delay or lose
	// the final exit packet, and must never trigger a second speculative boot.
	launched := make(chan error, 1)
	go func() {
		err := launch(ctx, boot)
		launched <- err
		if errors.Is(err, errLaunchUnconfirmed) {
			_ = ln.SetDeadline(time.Now().Add(5 * time.Second))
		} else if err != nil {
			ln.Close()
		}
	}()

	// The worker proves knowledge of the launch secret *and* its shell UID
	// through Android Binder. A local process advertising a fake ADB port
	// cannot impersonate the worker by reading the bootstrap.
	for range 8 {
		conn, err := ln.AcceptTCP()
		if err != nil {
			select {
			case launchErr := <-launched:
				if launchErr != nil {
					return nil, launchErr
				}
			default:
			}
			return nil, errors.New("worker did not connect")
		}
		conn.SetDeadline(time.Now().Add(3 * time.Second))
		var nonce [32]byte
		if _, err = io.ReadFull(conn, nonce[:]); err != nil || !confirm(ctx, boot.proof(nonce)) {
			conn.Close()
			continue
		}
		if _, err = conn.Write(boot.Secret[:]); err != nil {
			conn.Close()
			return nil, err
		}
		conn.SetDeadline(time.Time{})
		cc, err := (&http2.Transport{AllowHTTP: true, DisableCompression: true}).NewClientConn(conn)
		if err != nil {
			conn.Close()
			return nil, err
		}
		s := &Session{conn: cc, lost: make(chan struct{}, 1)}
		if err = s.ping(ctx); err != nil {
			s.Close()
			return nil, err
		}
		return s, nil
	}
	return nil, errors.New("worker authentication failed")
}

// Serve exits on loss of the App Node, including process death and explicit
// stop. No independent listener or resident daemon survives its owner.
func Serve(ctx context.Context, boot Bootstrap, attest func(context.Context, string) error, handler http.Handler) error {
	var nonce [32]byte
	rand.Read(nonce[:])
	if err := attest(ctx, boot.proof(nonce)); err != nil {
		return err
	}
	conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp4", fmt.Sprintf("127.0.0.1:%d", boot.Port))
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err = conn.Write(nonce[:]); err != nil {
		return err
	}
	var secret [32]byte
	if _, err = io.ReadFull(conn, secret[:]); err != nil || subtle.ConstantTimeCompare(secret[:], boot.Secret[:]) != 1 {
		return errors.New("unverified Node")
	}
	conn.SetDeadline(time.Time{})
	server := http2.Server{MaxConcurrentStreams: 32}
	server.ServeConn(conn, &http2.ServeConnOpts{Context: ctx, Handler: handler})
	return nil
}
