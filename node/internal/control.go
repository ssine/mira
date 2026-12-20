package node

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/ssine/mira/node/internal/accountegress"
	"github.com/ssine/mira/node/internal/antigravity"
	"github.com/ssine/mira/node/internal/clauderuntime"
	"github.com/ssine/mira/node/internal/transport"
)

type controlClient struct {
	notificationMu    sync.Mutex
	egress            *accountegress.Manager
	claude            *clauderuntime.Manager
	agy               *antigravity.Manager
	desktop           *desktopStatus
	configuration     config
	endpoints         *serverEndpointSelector
	runtime           *capabilityRuntime
	appServer         *appServerManager
	accountsMu        sync.Mutex
	desiredAccounts   []desiredCodexAccount
	localIndexDigest  []byte
	claudeLabels      []localClaudeLabel
	claudeLabelsKnown bool
	agyLabels         []localClaudeLabel
	agyLabelsKnown    bool
	accountRuntimes   map[string]*accountRuntime
	accountsClosed    bool
	http              *http.Client
	state             *persistedNodeState
	token             string
	nodeID            string
	desired           desiredAppServer
	writeMu           sync.Mutex
	connectionMu      sync.Mutex
	connection        transport.Conn
	websocketFailures int
	tunnelsMu         sync.Mutex
	tunnels           map[string]*websocket.Conn
	tunnelAccounts    map[string]appServerTunnelAccount
	fileMu            sync.Mutex
	fileWorkers       map[string]context.CancelFunc
	siteMu            sync.Mutex
	siteWorkers       map[string]*siteWorker
	sshMu             sync.Mutex
	sshWorkers        map[string]context.CancelFunc
}

type appServerTunnelAccount struct {
	manager  *appServerManager
	instance *appServerInstance
}

type registrationResponse struct {
	NodeID                   string                `json:"nodeId"`
	DesiredAppServer         desiredAppServer      `json:"desiredAppServer"`
	CodexAccounts            []desiredCodexAccount `json:"codexAccounts"`
	ClaudeAccounts           *[]localClaudeLabel   `json:"claudeAccounts"`
	AntigravityAccounts      *[]localClaudeLabel   `json:"antigravityAccounts"`
	HeartbeatIntervalSeconds int                   `json:"heartbeatIntervalSeconds"`
}

type heartbeatResponse struct {
	ReconnectControl    bool                  `json:"reconnectControl"`
	DesiredAppServer    desiredAppServer      `json:"desiredAppServer"`
	CodexAccounts       []desiredCodexAccount `json:"codexAccounts"`
	ClaudeAccounts      *[]localClaudeLabel   `json:"claudeAccounts"`
	AntigravityAccounts *[]localClaudeLabel   `json:"antigravityAccounts"`
}

type enrollmentResponse struct {
	EnrollmentID     string `json:"enrollmentId"`
	VerificationCode string `json:"verificationCode"`
	Status           string `json:"status"`
	NodeID           string `json:"nodeId"`
	ApprovedAt       string `json:"approvedAt"`
	ExpiresAt        string `json:"expiresAt"`
}

type controlHTTPError struct {
	method string
	route  string
	status int
	body   string
}

func (value *controlHTTPError) Error() string {
	return fmt.Sprintf("%s %s returned %d: %s", value.method, value.route, value.status, value.body)
}

type controlMessage struct {
	Type            string          `json:"type"`
	RequestID       string          `json:"requestId,omitempty"`
	Capability      string          `json:"capability,omitempty"`
	Params          json.RawMessage `json:"params,omitempty"`
	SessionID       string          `json:"sessionId,omitempty"`
	NodeAccountID   string          `json:"nodeAccountId,omitempty"`
	RuntimeID       string          `json:"runtimeId,omitempty"`
	Management      bool            `json:"accountManagement,omitempty"`
	AccountThreads  []string        `json:"accountThreads,omitempty"`
	Payload         string          `json:"payload,omitempty"`
	ClientPublicKey string          `json:"clientPublicKey,omitempty"`
}

func newControlClient(configuration config, runtimeValue *capabilityRuntime) *controlClient {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: platformCertificatePool()}
	httpClient := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	client := &controlClient{
		configuration: configuration, runtime: runtimeValue,
		egress:         accountegress.New(filepath.Dir(configuration.IdentityFile)),
		token:          configuration.Token,
		appServer:      newAppServerManager(configuration),
		http:           httpClient,
		tunnels:        make(map[string]*websocket.Conn),
		tunnelAccounts: make(map[string]appServerTunnelAccount),
		sshWorkers:     make(map[string]context.CancelFunc),
	}
	client.agy = antigravity.New(filepath.Dir(configuration.IdentityFile), client.egress)
	client.claude = clauderuntime.NewWithEgress(filepath.Dir(configuration.IdentityFile), client.egress)
	// The Node is the single renewer of its subscription logins.
	client.claude.StartLoginKeeper(Log)
	client.appServer.egress = client.egress
	client.endpoints = newServerEndpointSelector(configuration.ServerURL, httpClient)
	return client
}

func (client *controlClient) requestJSON(ctx context.Context, method string, route string, token string, body any, result any) error {
	var encoded []byte
	var err error
	if body != nil {
		encoded, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	server := client.endpoints.endpoint(ctx)
	response, err := client.doJSONRequest(ctx, method, server, route, token, encoded, body != nil)
	if (err != nil || serverEndpointUnavailable(response)) && ctx.Err() == nil {
		next := client.failServerEndpoint(server)
		if next != server {
			if response != nil {
				response.Body.Close()
			}
			response, err = client.doJSONRequest(ctx, method, next, route, token, encoded, body != nil)
		}
	}
	if err != nil {
		return err
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, 64*1024*1024))
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return &controlHTTPError{method: method, route: route, status: response.StatusCode, body: string(payload)}
	}
	if result != nil && len(payload) != 0 {
		if err := json.Unmarshal(payload, result); err != nil {
			return err
		}
	}
	return nil
}

func (client *controlClient) doJSONRequest(ctx context.Context, method, server, route, token string, encoded []byte, hasBody bool) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, server+route, bytes.NewReader(encoded))
	if err != nil {
		return nil, err
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("X-Mira-Client-Type", "node")
	if hasBody {
		request.Header.Set("Content-Type", "application/json")
	}
	return client.http.Do(request)
}

func serverEndpointUnavailable(response *http.Response) bool {
	if response == nil {
		return false
	}
	return response.StatusCode == http.StatusBadGateway ||
		response.StatusCode == http.StatusServiceUnavailable ||
		response.StatusCode == http.StatusGatewayTimeout
}

func (client *controlClient) failServerEndpoint(failed string) string {
	next := client.endpoints.fail(failed)
	if next != failed {
		Log("Mira Server endpoint failed over", map[string]any{"failedEndpoint": failed, "endpoint": next})
	}
	return next
}

func (client *controlClient) postJSON(ctx context.Context, route string, body any, result any) error {
	return client.requestJSON(ctx, http.MethodPost, route, client.token, body, result)
}

func (client *controlClient) registrationBody(ctx context.Context) map[string]any {
	identity := client.runtime.identity(ctx)
	machineStatus, _ := client.runtime.machineStatus(ctx)
	return map[string]any{
		"nodeKey": identity.NodeKey, "hostname": identity.Hostname,
		"platform": identity.Platform, "architecture": identity.Architecture,
		"nodeMode": identity.Mode, "nodeVersion": Version, "nodeBuild": CurrentBuild(),
		"capabilities":       client.runtime.advertisedCapabilities(ctx),
		"codexInstallations": client.appServer.installationsView(),
		"machineStatus":      machineStatus,
		"defaultDesiredAppServer": map[string]any{
			"running":         client.configuration.AppServerAutoStart && supportsAppServer(),
			"listenUrl":       client.configuration.AppServerListenURL,
			"codexPath":       nullableString(client.configuration.CodexBinary),
			"codexHome":       nullableString(client.configuration.AppServerCodexHome),
			"configOverrides": []string{}, "revision": 1,
		},
	}
}

func (client *controlClient) ensureCredential(ctx context.Context, body map[string]any) error {
	if client.token != "" {
		if nodeTokenPattern.FindStringSubmatch(client.token) == nil {
			return fmt.Errorf("configured token is not a Mira Node credential; remove the old shared token and enroll this node")
		}
		return nil
	}
	identity := client.runtime.identity(ctx)
	if client.state == nil {
		state, err := loadOrCreateNodeState(client.configuration, identity)
		if err != nil {
			return err
		}
		client.state = state
	}
	if client.state.NodeID != "" && client.state.Enrollment.Status == "approved" {
		client.token = client.state.Token
		return nil
	}
	if client.state.Enrollment.ID == "" {
		secretHash, err := client.state.credentialSecretHash()
		if err != nil {
			return err
		}
		requestBody := make(map[string]any, len(body)+2)
		for key, value := range body {
			requestBody[key] = value
		}
		requestBody["credentialId"] = client.state.CredentialID
		requestBody["credentialSecretHash"] = secretHash
		var enrollment enrollmentResponse
		if err := client.requestJSON(ctx, http.MethodPost, "/v1/node-enrollments", "", requestBody, &enrollment); err != nil {
			return err
		}
		if enrollment.EnrollmentID == "" {
			return fmt.Errorf("Mira Server returned an incomplete enrollment request")
		}
		client.state.Enrollment = enrollmentState{
			ID: enrollment.EnrollmentID, VerificationCode: enrollment.VerificationCode,
			Status: enrollment.Status, ExpiresAt: enrollment.ExpiresAt,
		}
		if err := client.state.save(client.configuration.IdentityFile); err != nil {
			return err
		}
		Log("Mira Node enrollment requested", map[string]any{
			"enrollmentId":     enrollment.EnrollmentID,
			"verificationCode": enrollment.VerificationCode,
			"nodeKey":          identity.NodeKey,
		})
		return fmt.Errorf("waiting for administrator approval; verification code %s", enrollment.VerificationCode)
	}

	var enrollment enrollmentResponse
	if err := client.requestJSON(
		ctx,
		http.MethodGet,
		"/v1/node-enrollments/"+client.state.Enrollment.ID,
		client.state.Token,
		nil,
		&enrollment,
	); err != nil {
		return err
	}
	client.state.Enrollment.Status = enrollment.Status
	switch enrollment.Status {
	case "pending":
		return fmt.Errorf("waiting for administrator approval; verification code %s", client.state.Enrollment.VerificationCode)
	case "rejected":
		if err := client.state.save(client.configuration.IdentityFile); err != nil {
			return err
		}
		return fmt.Errorf("node enrollment was rejected; reset the local identity to request approval again")
	case "expired":
		if err := client.state.resetCredential(); err != nil {
			return err
		}
		if err := client.state.save(client.configuration.IdentityFile); err != nil {
			return err
		}
		return fmt.Errorf("node enrollment expired; a new request will be created")
	case "approved":
		if enrollment.NodeID == "" {
			return fmt.Errorf("approved enrollment is missing nodeId")
		}
		client.state.markApproved(enrollment.NodeID, enrollment.ApprovedAt)
		if err := client.state.save(client.configuration.IdentityFile); err != nil {
			return err
		}
		client.token = client.state.Token
		Log("Mira Node enrollment approved", map[string]any{"nodeId": enrollment.NodeID, "nodeKey": identity.NodeKey})
		return nil
	default:
		return fmt.Errorf("Mira Server returned unknown enrollment status %q", enrollment.Status)
	}
}

// Losing the network leaves a running local worker alone. Explicit denial
// of the Node's credentials ends its shell session.
func (client *controlClient) stopDeniedShell(err error) {
	if e, ok := err.(*controlHTTPError); ok && (e.status == http.StatusUnauthorized || e.status == http.StatusForbidden) && client.runtime.shell != nil {
		client.runtime.shell.Stop()
	}
}

func (client *controlClient) register(ctx context.Context) error {
	if err := client.appServer.discover(ctx); err != nil {
		Log("Codex discovery failed", map[string]any{"error": err.Error()})
	}
	identity := client.runtime.identity(ctx)
	body := client.registrationBody(ctx)
	if err := client.ensureCredential(ctx, body); err != nil {
		return err
	}
	client.egress.SetStoreServer(client.configuration.ServerURL, client.token)
	client.appServer.setNodeCredential(client.token)
	var response registrationResponse
	if err := client.postJSON(ctx, "/v1/nodes/register", body, &response); err != nil {
		client.stopDeniedShell(err)
		if httpError, ok := err.(*controlHTTPError); ok && httpError.status == http.StatusForbidden && client.state != nil {
			client.closeTunnels()
			client.closeAccountRuntimes()
			client.accountsMu.Lock()
			client.accountRuntimes = nil
			client.desiredAccounts = nil
			client.accountsClosed = false
			client.accountsMu.Unlock()
			if resetErr := client.state.resetCredential(); resetErr == nil {
				_ = client.state.save(client.configuration.IdentityFile)
				client.token = ""
				return fmt.Errorf("Node credential was revoked; a fresh enrollment will be submitted")
			}
		}
		return err
	}
	if response.NodeID == "" {
		return fmt.Errorf("control server returned an empty node ID")
	}
	client.nodeID = response.NodeID
	keys, err := sshPublicKeys(client.token)
	if err != nil {
		return err
	}
	if err := client.postJSON(ctx, "/v1/nodes/"+client.nodeID+"/ssh/keys", keys, nil); err != nil {
		// An older Server can still provide all pre-SSH capabilities during rolling updates.
		if httpErr, ok := err.(*controlHTTPError); !ok || httpErr.status != http.StatusNotFound {
			return err
		}
	}
	client.desired = response.DesiredAppServer
	client.setLauncherLabels(response.ClaudeAccounts, response.AntigravityAccounts)
	client.setDesiredAccounts(response.CodexAccounts)
	if response.HeartbeatIntervalSeconds > 0 && firstEnv("MIRA_NODE_HEARTBEAT_SECONDS", "NODE_AGENT_HEARTBEAT_SECONDS") == "" {
		client.configuration.HeartbeatInterval = time.Duration(response.HeartbeatIntervalSeconds) * time.Second
	}
	Log("registered Mira Node", map[string]any{"nodeId": client.nodeID, "nodeKey": identity.NodeKey, "nodeMode": identity.Mode})
	return nil
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func (client *controlClient) heartbeat(ctx context.Context, sampler *heartbeatTelemetry) error {
	next := *sampler
	status, err := client.runtime.heartbeatStatus(ctx, &next)
	if err != nil {
		return err
	}
	body := map[string]any{
		"reportedAppServer": client.appServer.report(),
		"codexAccounts":     client.accountReports(),
	}
	// The Server retains omitted fields. Never send null or a partial snapshot.
	if status != nil {
		body["codexInstallations"] = client.appServer.installationsView()
		body["capabilities"] = client.runtime.advertisedCapabilities(ctx)
		body["machineStatus"] = status
	}
	if sampler.session != "" {
		body["controlSession"] = sampler.session
		body["heartbeatRttMs"] = sampler.lastRTT.Milliseconds()
		if next.signals.networkRevision != sampler.signals.networkRevision {
			body["networkChanged"] = true
		}
	}
	var response heartbeatResponse
	started := time.Now()
	if err := client.postJSON(ctx, "/v1/nodes/"+client.nodeID+"/heartbeat", body, &response); err != nil {
		client.stopDeniedShell(err)
		return err
	}
	if response.ReconnectControl && sampler.session != "" {
		return errReconnectControl
	}
	next.lastRTT = time.Since(started)
	*sampler = next
	client.desired = response.DesiredAppServer
	client.setLauncherLabels(response.ClaudeAccounts, response.AntigravityAccounts)
	client.setDesiredAccounts(response.CodexAccounts)
	return nil
}

func (client *controlClient) reconcile(ctx context.Context) error {
	return client.reconcileAccounts(ctx)
}

func (client *controlClient) websocketURL(ctx context.Context) (string, string, error) {
	server := client.endpoints.endpoint(ctx)
	endpoint, err := serverWebSocketURL(server, "/v1/nodes/"+client.nodeID+"/connect")
	return endpoint, server, err
}

func (client *controlClient) serve(ctx context.Context, sampler heartbeatTelemetry) error {
	defer client.desktop.update("reconnecting", "")
	endpoint, server, err := client.websocketURL(ctx)
	if err != nil {
		return err
	}
	dialer := *websocket.DefaultDialer
	// net/http adds h2 to its TLS config after the first HTTPS request. Gorilla
	// uses an HTTP/1.1 Upgrade handshake, so sharing that config breaks WSS after
	// enrollment against an HTTP/2-enabled reverse proxy such as Caddy.
	dialer.TLSClientConfig = client.http.Transport.(*http.Transport).TLSClientConfig.Clone()
	dialer.TLSClientConfig.NextProtos = []string{"http/1.1"}
	dialer.Subprotocols = []string{
		"mira-node-v1",
		"auth." + base64.RawURLEncoding.EncodeToString([]byte(client.token)),
	}
	connection, response, err := transport.Dial(ctx, &dialer, endpoint, nil, client.controlTransportMode())
	if err != nil {
		if ctx.Err() == nil && (response == nil || response.StatusCode == http.StatusBadGateway || response.StatusCode == http.StatusServiceUnavailable || response.StatusCode == http.StatusGatewayTimeout) {
			client.failServerEndpoint(server)
		}
		if response != nil {
			return fmt.Errorf("connect control websocket: %w (HTTP %d)", err, response.StatusCode)
		}
		return fmt.Errorf("connect control websocket: %w", err)
	}
	client.connectionMu.Lock()
	client.connection = connection
	connectedAt := time.Now()
	client.connectionMu.Unlock()
	stopConnection := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = connection.Close()
		case <-stopConnection:
		}
	}()
	defer func() {
		close(stopConnection)
		client.connectionMu.Lock()
		if _, isWS := connection.(*websocket.Conn); isWS && ctx.Err() == nil {
			if time.Since(connectedAt) < time.Minute {
				client.websocketFailures++
			} else {
				client.websocketFailures = 0
			}
		}
		if client.connection == connection {
			client.connection = nil
		}
		client.connectionMu.Unlock()
		client.closeTunnels()
		connection.Close()
	}()
	connection.SetReadLimit(16 * 1024 * 1024)
	sampler.session, err = randomUUID()
	if err != nil {
		return err
	}
	if err := client.writeControl(map[string]any{
		"type": "hello", "sessionId": sampler.session, "fileTransferV1": true, "nodeId": client.nodeID, "nodeVersion": Version, "protocolVersion": ProtocolVersion,
	}); err != nil {
		if ctx.Err() == nil {
			client.failServerEndpoint(server)
		}
		return err
	}
	Log("connected reverse capability channel", map[string]any{"nodeId": client.nodeID})
	client.desktop.update("online", "")

	loopCtx, cancel := context.WithCancel(ctx)
	beatDone := make(chan struct{})
	defer func() { cancel(); <-beatDone }()
	go func() { defer close(beatDone); client.heartbeatLoop(loopCtx, sampler, connection) }()
	for {
		var message controlMessage
		if err := connection.ReadJSON(&message); err != nil {
			if ctx.Err() == nil {
				client.failServerEndpoint(server)
			}
			return err
		}
		client.handleMessage(loopCtx, message)
	}
}

func (client *controlClient) controlTransportMode() string {
	client.connectionMu.Lock()
	defer client.connectionMu.Unlock()
	mode := client.configuration.Transport
	if (mode == "" || mode == "auto") && client.websocketFailures >= 2 {
		return "https"
	}
	return mode
}

var errReconnectControl = errors.New("control channel expired")

func (client *controlClient) heartbeatLoop(ctx context.Context, sampler heartbeatTelemetry, connection transport.Conn) {
	failures := 0
	ticker := time.NewTicker(client.configuration.HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			beatCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := client.heartbeat(beatCtx, &sampler)
			cancel()
			if err != nil {
				failures++
				if errors.Is(err, errReconnectControl) || failures >= 3 {
					_ = connection.Close()
					return
				}
				if ctx.Err() == nil {
					Log("heartbeat failed", map[string]any{"error": err.Error()})
				}
				continue
			}
			failures = 0
			if err := client.reconcile(ctx); err != nil && ctx.Err() == nil {
				Log("App Server reconciliation failed", map[string]any{"error": err.Error()})
			}
		}
	}
}

func (client *controlClient) handleMessage(ctx context.Context, message controlMessage) {
	switch message.Type {
	case "control.ping":
		_ = client.writeControl(map[string]any{"type": "control.pong", "requestId": message.RequestID})
	case "account.retire":
		manager, err := client.accountManager(message.NodeAccountID)
		if err == nil {
			manager.mu.Lock()
			if manager.managementSession != message.SessionID || manager.instance == nil || manager.instance.runtimeID != message.RuntimeID {
				err = fmt.Errorf("account runtime changed during handoff")
			} else {
				err = manager.stopLocked()
			}
			manager.mu.Unlock()
		}
		result := map[string]any{"type": "account.result", "sessionId": message.SessionID, "result": map[string]any{"retired": err == nil}}
		if err != nil {
			result["error"] = err.Error()
		}
		_ = client.writeControl(result)
	case "account.configure":
		// Configuration is bounded and serialized with runtime reconciliation.
		result, err := client.configureCodexAccount(message.NodeAccountID, message.Params)
		response := map[string]any{"type": "account.result", "sessionId": message.SessionID, "result": result}
		if err != nil {
			response["error"] = err.Error()
		}
		_ = client.writeControl(response)
	case "file.open", "file.transfer":
		client.startFileStream(ctx, message)
	case "file.close":
		client.stopFileStream(message.SessionID)
	case "site.open":
		client.startSiteStream(ctx, message)
	case "site.close":
		client.stopSiteStream(message.SessionID)
	case "ssh.open":
		client.startSSH(ctx, message)
	case "ssh.close":
		client.stopSSH(message.SessionID)
	case "notification.deliver":
		// One small native delivery at a time; never block heartbeat or App Server traffic.
		if len(message.Params) > 4096 || !client.notificationMu.TryLock() {
			return
		}
		go func() {
			defer client.notificationMu.Unlock()
			deliveryCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			result, err := client.runtime.bridge.deliverCompletion(deliveryCtx, message.Params, client.configuration.ServerURL)
			response := map[string]any{"type": "response", "requestId": message.RequestID, "ok": err == nil}
			if err != nil {
				response["error"] = map[string]any{"message": "native notification unavailable"}
			} else {
				response["result"] = result
			}
			_ = client.writeControl(response)
		}()
	case "request":
		go func() {
			var result any
			var err error
			if message.Capability == "egress" {
				var params map[string]any
				if err = json.Unmarshal(message.Params, &params); err == nil {
					result, err = client.handleAccountEgress(params)
				}
			} else if message.Capability == "claude" || message.Capability == "antigravity" {
				var params map[string]any
				if err = json.Unmarshal(message.Params, &params); err == nil {
					params["endpoint"] = client.endpoints.endpoint(ctx)
					params["credential"] = client.token
					if message.Capability == "antigravity" {
						result, err = client.agy.Call(ctx, params)
					} else {
						result, err = client.claude.Call(params)
					}
				}
			} else {
				result, err = client.runtime.execute(ctx, message.Capability, message.Params)
			}
			response := map[string]any{"type": "response", "requestId": message.RequestID, "ok": err == nil}
			if err != nil {
				response["error"] = map[string]any{"message": err.Error()}
			} else {
				response["result"] = result
			}
			if writeErr := client.writeControl(response); writeErr != nil && ctx.Err() == nil {
				Log("write capability response failed", map[string]any{"error": writeErr.Error()})
			}
		}()
	case "appserver.open":
		// Preserve control-channel ordering: the server may forward the first
		// initialize message immediately after appserver.open.
		if err := client.openManagedAccountTunnel(ctx, message.SessionID, message.NodeAccountID, message.RuntimeID, message.Management, message.AccountThreads...); err != nil {
			code := "account_unavailable"
			if errors.Is(err, errCodexAccountBusy) {
				code = "account_busy"
			}
			if len(message.AccountThreads) > 0 {
				code = "thread_handoff_failed"
			}
			_ = client.writeControl(map[string]any{"type": "appserver.error", "sessionId": message.SessionID, "error": err.Error(), "code": code})
		}
	case "appserver.message":
		client.tunnelsMu.Lock()
		tunnel := client.tunnels[message.SessionID]
		account := client.tunnelAccounts[message.SessionID]
		client.tunnelsMu.Unlock()
		if tunnel == nil {
			_ = client.writeControl(map[string]any{"type": "appserver.error", "sessionId": message.SessionID, "error": "tunnel is not open"})
			return
		}
		if account.manager != nil {
			if err := account.manager.reserveAccountRequest(account.instance, message.SessionID, []byte(message.Payload)); err != nil {
				var request map[string]any
				_ = json.Unmarshal([]byte(message.Payload), &request)
				payload, _ := json.Marshal(map[string]any{"id": request["id"], "error": map[string]any{"code": -32009, "message": err.Error()}})
				_ = client.writeControl(map[string]any{"type": "appserver.message", "sessionId": message.SessionID, "payload": string(payload)})
				return
			}
		}
		if err := tunnel.WriteMessage(websocket.TextMessage, []byte(message.Payload)); err != nil {
			_ = client.writeControl(map[string]any{"type": "appserver.error", "sessionId": message.SessionID, "error": err.Error()})
		}
	case "appserver.close":
		client.closeTunnel(message.SessionID)
	}
}

func (client *controlClient) writeControl(value any) error {
	client.connectionMu.Lock()
	connection := client.connection
	client.connectionMu.Unlock()
	if connection == nil {
		return fmt.Errorf("control channel is offline")
	}
	client.writeMu.Lock()
	defer client.writeMu.Unlock()
	err := connection.SetWriteDeadline(time.Now().Add(15 * time.Second))
	if err == nil {
		err = connection.WriteJSON(value)
	}
	if err != nil {
		_ = connection.Close()
	}
	return err
}

func (client *controlClient) openAppServerTunnel(ctx context.Context, sessionID string) error {
	return client.openAccountTunnel(ctx, sessionID, "", "")
}

func (client *controlClient) openAccountTunnel(ctx context.Context, sessionID, accountID, runtimeID string) error {
	return client.openManagedAccountTunnel(ctx, sessionID, accountID, runtimeID, false)
}

func (client *controlClient) openManagedAccountTunnel(ctx context.Context, sessionID, accountID, runtimeID string, management bool, threadIDs ...string) error {
	if sessionID == "" {
		return fmt.Errorf("sessionId is required")
	}
	manager, err := client.accountManager(accountID)
	if err != nil {
		return err
	}
	if runtimeID != "" && manager.report()["runtimeId"] != runtimeID {
		return fmt.Errorf("account runtime was replaced")
	}
	if management {
		if err := manager.beginAccountManagement(sessionID); err != nil {
			return err
		}
	}
	if len(threadIDs) > 0 {
		if management {
			manager.endAccountManagement(sessionID)
			return fmt.Errorf("account and thread management cannot overlap")
		}
		if err := manager.beginThreadManagement(sessionID, threadIDs); err != nil {
			return err
		}
	}
	opened := false
	defer func() {
		if !opened {
			manager.endThreadManagement(sessionID)
		}
		if management && !opened {
			manager.endAccountManagement(sessionID)
		}
	}()
	manager.mu.Lock()
	instance := manager.instance
	ok := instance != nil && instance.ready && !channelClosed(instance.done)
	manager.mu.Unlock()
	if !ok {
		return fmt.Errorf("local App Server is not running")
	}
	if runtimeID != "" && instance.runtimeID != runtimeID {
		return fmt.Errorf("account runtime was replaced")
	}
	client.tunnelsMu.Lock()
	if client.tunnels[sessionID] != nil {
		client.tunnelsMu.Unlock()
		return nil
	}
	client.tunnelsMu.Unlock()
	tunnel, _, err := websocket.DefaultDialer.DialContext(ctx, instance.listenURL, nil)
	if err != nil {
		return fmt.Errorf("connect local App Server: %w", err)
	}
	tunnel.SetReadLimit(16 * 1024 * 1024)
	client.tunnelsMu.Lock()
	client.tunnels[sessionID] = tunnel
	if client.tunnelAccounts == nil {
		client.tunnelAccounts = map[string]appServerTunnelAccount{}
	}
	client.tunnelAccounts[sessionID] = appServerTunnelAccount{manager: manager, instance: instance}
	client.tunnelsMu.Unlock()
	if err := client.writeControl(map[string]any{"type": "appserver.opened", "sessionId": sessionID}); err != nil {
		client.closeTunnel(sessionID)
		return err
	}
	go func() {
		defer func() {
			_ = tunnel.Close()
			manager.endThreadManagement(sessionID)
			if management {
				manager.endAccountManagement(sessionID)
			}
			client.closeCurrentTunnel(sessionID, tunnel)
			_ = client.writeControl(map[string]any{"type": "appserver.closed", "sessionId": sessionID})
		}()
		for {
			messageType, payload, err := tunnel.ReadMessage()
			if err != nil {
				return
			}
			if messageType != websocket.TextMessage {
				continue
			}
			manager.observeAccountResponse(instance, sessionID, payload)
			client.tunnelsMu.Lock()
			attached := client.tunnels[sessionID] == tunnel
			client.tunnelsMu.Unlock()
			if !attached {
				if !manager.hasPendingAccountRequests(instance, sessionID) {
					return
				}
				continue
			}
			if err := client.writeControl(map[string]any{"type": "appserver.message", "sessionId": sessionID, "payload": string(payload)}); err != nil {
				client.closeCurrentTunnel(sessionID, tunnel)
			}
		}
	}()
	opened = true
	return nil
}

func (client *controlClient) closeTunnel(sessionID string) {
	client.closeCurrentTunnel(sessionID, nil)
}

func (client *controlClient) closeCurrentTunnel(sessionID string, expected *websocket.Conn) {
	client.tunnelsMu.Lock()
	tunnel := client.tunnels[sessionID]
	if expected != nil && tunnel != expected {
		client.tunnelsMu.Unlock()
		return
	}
	account := client.tunnelAccounts[sessionID]
	delete(client.tunnels, sessionID)
	delete(client.tunnelAccounts, sessionID)
	client.tunnelsMu.Unlock()
	closeAccountTunnelConnection(tunnel, account, sessionID)
}

// Losing the browser/Server does not cancel an accepted local RPC. Drain its
// reply before closing the local socket so pending markers can be acknowledged.
// Pending requests already have an account-wide capacity bound. Keep their
// sockets until the acknowledgement or runtime exit; a short drain deadline
// can permanently strand a slow resume's reservation after its browser leaves.
// A failed read retains unknown requests, never invents success.
func closeAccountTunnelConnection(tunnel *websocket.Conn, account appServerTunnelAccount, sessionID string) {
	if tunnel == nil {
		return
	}
	if account.manager != nil && account.manager.hasPendingAccountRequests(account.instance, sessionID) {
		return
	}
	_ = tunnel.Close()
}

func (client *controlClient) closeTunnels() {
	client.tunnelsMu.Lock()
	tunnels := client.tunnels
	accounts := client.tunnelAccounts
	client.tunnels = make(map[string]*websocket.Conn)
	client.tunnelAccounts = make(map[string]appServerTunnelAccount)
	client.tunnelsMu.Unlock()
	for sessionID, tunnel := range tunnels {
		closeAccountTunnelConnection(tunnel, accounts[sessionID], sessionID)
	}
}

func (client *controlClient) close() {
	if client.agy != nil {
		client.agy.Close()
	}
	if client.claude != nil {
		client.claude.Close()
	}
	if client.egress != nil {
		client.egress.Close()
	}
	client.connectionMu.Lock()
	connection := client.connection
	client.connection = nil
	client.connectionMu.Unlock()
	if connection != nil {
		_ = connection.Close()
	}
	client.closeTunnels()
	client.closeAccountRuntimes()
}
