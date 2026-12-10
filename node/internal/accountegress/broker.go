// The broker lends a reference to an already managed gateway. Closing the
// local connection releases just that caller's reference, including on crash.
package accountegress

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ssine/mira/node/internal/hostlock"
)

const brokerKeyFile = "gateway-broker.key"
const brokerTimeout = gatewayReadyTimeout + 5*time.Second

type brokerReply struct {
	Port  uint16
	Error string
}

func brokerMAC(key []byte, role string, parts ...[]byte) []byte {
	m := hmac.New(sha256.New, key)
	io.WriteString(m, role)
	for _, p := range parts {
		m.Write(p)
	}
	return m.Sum(nil)
}

// ServeLocal is tied to the Node lifetime, independent of Server connectivity.
func (m *Manager) ServeLocal(ctx context.Context) (func(), error) {
	if err := os.MkdirAll(m.root, 0700); err != nil {
		return nil, err
	}
	lock, err := hostlock.Acquire(ctx, filepath.Join(m.root, "gateway-broker.lock"), 100*time.Millisecond)
	if err != nil {
		return nil, err
	}
	ln, err := listenBroker(m.root)
	if err != nil {
		lock.Close()
		return nil, err
	}
	var key [32]byte
	rand.Read(key[:])
	if err = writeAtomic(filepath.Join(m.root, brokerKeyFile), key[:], 0600); err != nil {
		ln.Close()
		lock.Close()
		return nil, err
	}
	life, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		stop := context.AfterFunc(life, func() { ln.Close() })
		defer stop()
		slots := make(chan struct{}, 256)
		for {
			c, e := ln.Accept()
			if e != nil {
				return
			}
			select {
			case slots <- struct{}{}:
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer func() { <-slots }()
					defer c.Close()
					stop := context.AfterFunc(life, func() { c.Close() })
					defer stop()
					m.serveLease(c, key[:])
				}()
			default:
				c.Close()
			}
		}
	}()
	return func() { cancel(); ln.Close(); wg.Wait(); lock.Close() }, nil
}

func (m *Manager) serveLease(c net.Conn, key []byte) {
	c.SetDeadline(time.Now().Add(brokerTimeout))
	var nonce [32]byte
	rand.Read(nonce[:])
	if _, err := c.Write(nonce[:]); err != nil {
		return
	}
	var request [36 + 32 + 32]byte // binding UUID, client nonce, authenticator
	if _, err := io.ReadFull(c, request[:]); err != nil {
		return
	}
	id := string(request[:36])
	if !accountIDPattern.MatchString(id) || !hmac.Equal(request[68:], brokerMAC(key, "lease", nonce[:], request[:68])) {
		return
	}
	reply := brokerReply{}
	env, release, err := m.Acquire(id)
	if err != nil {
		reply.Error = "account gateway unavailable: " + err.Error()
	} else {
		defer release()
		if proxy := env["HTTPS_PROXY"]; proxy != "" {
			u, e := url.Parse(proxy)
			if e != nil {
				return
			}
			port, e := strconv.ParseUint(u.Port(), 10, 16)
			if e != nil || u.Hostname() != "127.0.0.1" {
				return
			}
			reply.Port = uint16(port)
			if m.preparePeer != nil {
				if e = m.preparePeer(c, m.root, id, int(port)); e != nil {
					reply.Port = 0
					reply.Error = "local gateway guard preparation failed"
				}
			}
		}
	}
	if len(reply.Error) > 512 {
		reply.Error = "account gateway unavailable"
	}
	data, _ := json.Marshal(reply)
	buf := binary.BigEndian.AppendUint16(nil, uint16(len(data)))
	buf = append(buf, data...)
	buf = append(buf, brokerMAC(key, "reply", nonce[:], request[:68], data)...)
	if _, err = c.Write(buf); err != nil || reply.Error != "" {
		return
	}
	c.SetDeadline(time.Time{})
	var end [1]byte
	io.ReadFull(c, end[:])
}

// A missing listener means a standalone launcher may own its own gateway.
// Authentication, access and protocol failures must never select that fallback.
func (m *Manager) borrow(id string, config storedConfig) (map[string]string, func(), bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c, err := dialBroker(ctx, m.sourceRoot)
	if err != nil {
		if brokerAbsent(err) {
			return nil, nil, false, nil
		}
		return nil, nil, true, fmt.Errorf("connect local gateway broker: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			c.Close()
		}
	}()
	c.SetDeadline(time.Now().Add(brokerTimeout))
	key, err := os.ReadFile(filepath.Join(m.sourceRoot, brokerKeyFile))
	if err != nil || len(key) != 32 {
		return nil, nil, true, errors.New("cannot authenticate local gateway broker")
	}
	var nonce [32]byte
	if _, err = io.ReadFull(c, nonce[:]); err != nil {
		return nil, nil, true, err
	}
	var clientNonce [32]byte
	rand.Read(clientNonce[:])
	request := append([]byte(id), clientNonce[:]...)
	proof := brokerMAC(key, "lease", nonce[:], request)
	if _, err = c.Write(append(request, proof...)); err != nil {
		return nil, nil, true, err
	}
	var size uint16
	if err = binary.Read(c, binary.BigEndian, &size); err != nil || size == 0 || size > 1024 {
		return nil, nil, true, errors.New("invalid local gateway reply")
	}
	data := make([]byte, int(size)+32)
	if _, err = io.ReadFull(c, data); err != nil {
		return nil, nil, true, err
	}
	if !hmac.Equal(data[size:], brokerMAC(key, "reply", nonce[:], request, data[:size])) {
		return nil, nil, true, errors.New("invalid local gateway authenticator")
	}
	var reply brokerReply
	if err = json.Unmarshal(data[:size], &reply); err != nil {
		return nil, nil, true, err
	}
	if reply.Error != "" {
		return nil, nil, true, errors.New(reply.Error)
	}
	if int(reply.Port) != config.ListenPort {
		return nil, nil, true, errors.New("account gateway configuration changed during launch")
	}
	ok = true
	c.SetDeadline(time.Time{})
	env := m.environment(valueFor(config))
	env["MIRA_NODE_ACCOUNT_GATEWAY"] = id
	return env, func() { c.Close() }, true, nil
}

func brokerName(root string) string {
	abs, _ := filepath.Abs(root)
	if os.PathSeparator == '\\' {
		abs = strings.ToLower(abs)
	}
	return fmt.Sprintf("mira-gateway-%x", sha256.Sum256([]byte(abs)))
}
