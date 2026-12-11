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
	Port       uint16
	StoreToken string `json:",omitempty"`
	Error      string
}

type brokerGuardRequest struct {
	Engines []string `json:"engines,omitempty"`
	Probe   string   `json:"probe,omitempty"`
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
	storeLease := hmac.Equal(request[68:], brokerMAC(key, "codex-store", nonce[:], request[:68]))
	guardRegs := hmac.Equal(request[68:], brokerMAC(key, "guard-engines", nonce[:], request[:68]))
	if !accountIDPattern.MatchString(id) || (!storeLease && !guardRegs && !hmac.Equal(request[68:], brokerMAC(key, "lease", nonce[:], request[:68]))) {
		return
	}
	reply := brokerReply{}
	if guardRegs {
		var size uint16
		if binary.Read(c, binary.BigEndian, &size) != nil || size == 0 || size > 4096 {
			return
		}
		data := make([]byte, int(size)+32)
		if _, err := io.ReadFull(c, data); err != nil || !hmac.Equal(data[size:], brokerMAC(key, "guard-fields", nonce[:], request[:68], data[:size])) {
			return
		}
		var req brokerGuardRequest
		if json.Unmarshal(data[:size], &req) != nil {
			return
		}
		stored, err := readStored(filepath.Join(m.root, id, "config.json"))
		if err != nil {
			reply.Error = "account gateway unavailable"
		} else if m.preparePeer != nil {
			if e := m.preparePeer(c, m.root, id, stored.ListenPort, req.Engines, req.Probe); e != nil {
				reply.Error = "local gateway guard preparation failed"
			}
		}
		if len(reply.Error) > 512 {
			reply.Error = "local gateway guard preparation failed"
		}
		out, _ := json.Marshal(reply)
		buf := binary.BigEndian.AppendUint16(nil, uint16(len(out)))
		buf = append(buf, out...)
		buf = append(buf, brokerMAC(key, "reply", nonce[:], request[:68], out)...)
		_, _ = c.Write(buf)
		return
	}
	var binding *StoreBinding
	if storeLease {
		var size uint16
		if binary.Read(c, binary.BigEndian, &size) != nil || size == 0 || size > 512 {
			return
		}
		data := make([]byte, int(size)+32)
		if _, err := io.ReadFull(c, data); err != nil || !hmac.Equal(data[size:], brokerMAC(key, "store-fields", nonce[:], request[:68], data[:size])) {
			return
		}
		binding = &StoreBinding{}
		if json.Unmarshal(data[:size], binding) != nil {
			return
		}
		m.mu.Lock()
		binding.Endpoint, binding.Credential = m.storeEndpoint, m.storeCredential
		m.mu.Unlock()
	}
	env, release, err := m.acquireWithStore(id, binding)
	if err != nil {
		reply.Error = "account gateway unavailable: " + err.Error()
	} else {
		defer release()
		reply.StoreToken = env["MIRA_NODE_TOKEN"]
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
				if e = m.preparePeer(c, m.root, id, int(port), nil, ""); e != nil {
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
func (m *Manager) borrow(id string, config storedConfig, store *StoreBinding) (map[string]string, func(), bool, error) {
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
	role := "lease"
	if store != nil {
		role = "codex-store"
	}
	proof := brokerMAC(key, role, nonce[:], request)
	frame := append(append([]byte(nil), request...), proof...)
	if store != nil {
		data, e := json.Marshal(store)
		if e != nil || len(data) > 512 {
			return nil, nil, true, errors.New("invalid Codex store lease")
		}
		frame = binary.BigEndian.AppendUint16(frame, uint16(len(data)))
		frame = append(frame, data...)
		frame = append(frame, brokerMAC(key, "store-fields", nonce[:], request, data)...)
	}
	if _, err = c.Write(frame); err != nil {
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
	if store != nil && reply.StoreToken == "" {
		return nil, nil, true, errors.New("local Node does not support Codex store leases")
	}
	ok = true
	c.SetDeadline(time.Time{})
	env := m.environment(valueFor(config))
	env["MIRA_NODE_ACCOUNT_GATEWAY"] = id
	if store != nil {
		env["MIRA_NODE_TOKEN"] = reply.StoreToken
	}
	return env, func() { c.Close() }, true, nil
}

func registerBrokerEngines(root, id string, engines []string, probe string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c, err := dialBroker(ctx, root)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(brokerTimeout))
	key, err := os.ReadFile(filepath.Join(root, brokerKeyFile))
	if err != nil || len(key) != 32 {
		return errors.New("cannot authenticate local gateway broker")
	}
	var nonce [32]byte
	if _, err = io.ReadFull(c, nonce[:]); err != nil {
		return err
	}
	var clientNonce [32]byte
	rand.Read(clientNonce[:])
	request := append([]byte(id), clientNonce[:]...)
	proof := brokerMAC(key, "guard-engines", nonce[:], request)
	data, err := json.Marshal(brokerGuardRequest{Engines: engines, Probe: probe})
	if err != nil || len(data) > 4096 {
		return errors.New("invalid guard registration")
	}
	frame := append(append([]byte(nil), request...), proof...)
	frame = binary.BigEndian.AppendUint16(frame, uint16(len(data)))
	frame = append(frame, data...)
	frame = append(frame, brokerMAC(key, "guard-fields", nonce[:], request, data)...)
	if _, err = c.Write(frame); err != nil {
		return err
	}
	var size uint16
	if err = binary.Read(c, binary.BigEndian, &size); err != nil || size == 0 || size > 1024 {
		return errors.New("invalid local gateway reply")
	}
	resp := make([]byte, int(size)+32)
	if _, err = io.ReadFull(c, resp); err != nil {
		return err
	}
	if !hmac.Equal(resp[size:], brokerMAC(key, "reply", nonce[:], request, resp[:size])) {
		return errors.New("invalid local gateway authenticator")
	}
	var reply brokerReply
	if err = json.Unmarshal(resp[:size], &reply); err != nil {
		return err
	}
	if reply.Error != "" {
		return errors.New(reply.Error)
	}
	return nil
}

func brokerName(root string) string {
	abs, _ := filepath.Abs(root)
	if os.PathSeparator == '\\' {
		abs = strings.ToLower(abs)
	}
	return fmt.Sprintf("mira-gateway-%x", sha256.Sum256([]byte(abs)))
}
