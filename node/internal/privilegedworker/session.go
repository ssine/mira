// Package privilegedworker is the transport shared by a rootd-launched
// privileged Mira worker and the app-UID Node that owns its session.
package privilegedworker

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"golang.org/x/net/http2"
)

type Bootstrap struct {
	Port   int      `json:"port"`
	Roots  []string `json:"roots"`
	Secret [32]byte `json:"secret"`
}

type Session struct {
	conn *http2.ClientConn
	lost chan struct{}
}

// Lost reports a closed worker connection. A caller may also detect a silent
// peer loss with Ping.
func (s *Session) Lost() <-chan struct{} { return s.lost }

func (s *Session) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	return s.conn.Ping(ctx)
}

func (s *Session) Request(ctx context.Context, operation string, data json.RawMessage) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/"+operation, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	res, err := s.conn.RoundTrip(req)
	if err != nil {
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

// Start listens on loopback and invokes launch after filling the bootstrap
// port and secret. The launched worker must connect back with the same secret.
func Start(ctx context.Context, boot Bootstrap, launch func(context.Context, Bootstrap) error) (*Session, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, err
	}
	defer listener.Close()
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	boot.Port = listener.Addr().(*net.TCPAddr).Port
	if _, err := rand.Read(boot.Secret[:]); err != nil {
		return nil, err
	}
	launched := make(chan error, 1)
	go func() {
		err := launch(ctx, boot)
		launched <- err
		if err != nil {
			_ = listener.Close()
		}
	}()
	conn, err := listener.AcceptTCP()
	if err != nil {
		select {
		case launchErr := <-launched:
			if launchErr != nil {
				return nil, launchErr
			}
		default:
		}
		return nil, errors.New("privileged worker did not connect")
	}
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	var nonce [32]byte
	if _, err := io.ReadFull(conn, nonce[:]); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("worker nonce: %w", err)
	}
	if _, err := conn.Write(boot.Secret[:]); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("worker secret: %w", err)
	}
	_ = conn.SetDeadline(time.Time{})
	cc, err := (&http2.Transport{AllowHTTP: true, DisableCompression: true}).NewClientConn(conn)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	session := &Session{conn: cc, lost: make(chan struct{}, 1)}
	if err := session.conn.Ping(ctx); err != nil {
		session.Close()
		_ = conn.Close()
		return nil, err
	}
	return session, nil
}

// Serve runs inside the root worker. It proves possession of the one-shot
// secret and then serves the private HTTP/2 capability API.
func Serve(ctx context.Context, boot Bootstrap, handler http.Handler) error {
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(
		ctx, "tcp4", fmt.Sprintf("127.0.0.1:%d", boot.Port))
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	if _, err := conn.Write(nonce[:]); err != nil {
		return err
	}
	var secret [32]byte
	if _, err := io.ReadFull(conn, secret[:]); err != nil {
		return err
	}
	if secret != boot.Secret {
		return errors.New("privileged worker secret mismatch")
	}
	_ = conn.SetDeadline(time.Time{})
	server := http2.Server{MaxConcurrentStreams: 32}
	server.ServeConn(conn, &http2.ServeConnOpts{Context: ctx, Handler: handler})
	return nil
}
