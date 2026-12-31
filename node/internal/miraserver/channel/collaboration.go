package channel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ssine/mira/node/internal/miraserver/foundation"
	"github.com/ssine/mira/node/internal/miraserver/nodes"
)

const collaborationActor = "mira-collaboration"

var ErrSteerRejected = errors.New("Codex rejected the additional input")
var ErrConversationBusy = errors.New("Mira conversation is busy")

type collaborationCall func(string, map[string]any) (map[string]any, error)

func (c *Channel) collaborationRPC(ctx context.Context, target *nodes.Node, run func(*proxy, collaborationCall) (string, error)) (string, error) {
	replies := make(chan map[string]any, 8)
	closed := make(chan struct{})
	transport := &socket{internalClose: func() { close(closed) }, internalWrite: func(raw []byte) error {
		m, e := decodeObject(raw)
		if e != nil {
			return e
		}
		if _, ok := m["id"]; ok && m["method"] == nil {
			select {
			case replies <- m:
			default:
				return errors.New("collaboration RPC buffer full")
			}
		}
		return nil
	}}
	client := c.attachProxy(target.NodeID, transport, &foundation.Principal{Kind: "internal", SubjectID: collaborationActor}, "personal", target)
	if client == nil {
		return "", errors.New("execution Node is offline")
	}
	defer c.markProxyClientClosed(client, false)
	seq := 0
	call := func(method string, params map[string]any) (map[string]any, error) {
		seq++
		id := fmt.Sprint(seq)
		payload, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
		if err != nil {
			return nil, err
		}
		if err = c.forwardProxyClientMessage(ctx, client, payload); err != nil {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-closed:
			return nil, errors.New("collaboration connection closed before acknowledgement")
		case msg := <-replies:
			if msg["id"] != id {
				return nil, errors.New("unexpected broker acknowledgement")
			}
			if msg["error"] != nil {
				if stringValue(recoveryObject(msg["error"])["message"]) == ErrConversationBusy.Error() {
					return nil, ErrConversationBusy
				}
				if method == "turn/steer" {
					return nil, ErrSteerRejected
				}
				return nil, fmt.Errorf("%s rejected by Codex", method)
			}
			return recoveryObject(msg["result"]), nil
		}
	}
	if _, err := call("initialize", map[string]any{"clientInfo": map[string]any{"name": "codex-tui", "version": codexClientVersion(target)}, "capabilities": map[string]any{"experimentalApi": true, "requiredHumanApproval": true}}); err != nil {
		return "", err
	}
	if err := c.forwardProxyClientMessage(ctx, client, []byte(`{"method":"initialized"}`)); err != nil {
		return "", err
	}
	return run(client, call)
}

// CollaborationSteer goes through the same account and deletion gates, but never
// resumes a thread, claims a new turn, or takes over its completion subscription.
func (c *Channel) CollaborationSteer(ctx context.Context, target *nodes.Node, thread, expected, text string, before func() error) (string, error) {
	return c.collaborationRPC(ctx, target, func(_ *proxy, call collaborationCall) (string, error) {
		if err := before(); err != nil {
			return "", err
		}
		result, err := call("turn/steer", map[string]any{
			"threadId": thread, "expectedTurnId": expected,
			"input": []any{map[string]any{"type": "text", "text": text, "text_elements": []any{}}},
		})
		if err != nil {
			return "", err
		}
		if result["turnId"] != expected {
			return "", errors.New("unexpected Codex steer acknowledgement")
		}
		return expected, nil
	})
}

// CollaborationTurn uses precisely the Web proxy, including its runtime tools,
// storage gates and detached-subscription lifetime. A browser is never required.
func (c *Channel) CollaborationTurn(ctx context.Context, target *nodes.Node, thread, requestID string, start, turn map[string]any, willCreate func(), created func(string) error, willStart func() error) (string, error) {
	return c.collaborationRPC(ctx, target, func(client *proxy, call collaborationCall) (string, error) {
		method := "thread/start"
		if thread != "" {
			method = "thread/resume"
			start["threadId"] = thread
		} else {
			willCreate()
		}
		result, err := call(method, start)
		if err != nil {
			return "", err
		}
		bound := stringValue(recoveryObject(result["thread"])["id"])
		if bound == "" || thread != "" && bound != thread {
			return "", errors.New("unexpected Codex conversation")
		}
		if thread == "" {
			if err = created(bound); err != nil {
				return "", err
			}
		}
		if err = willStart(); err != nil {
			return "", err
		}
		client.mu.Lock()
		client.collaborationRequest = requestID
		client.mu.Unlock()
		turn["threadId"] = bound
		result, err = call("turn/start", turn)
		if err != nil {
			return "", err
		}
		id := stringValue(recoveryObject(result["turn"])["id"])
		if id == "" {
			return "", errors.New("missing Codex turn acknowledgement")
		}
		return id, nil
	})
}

// Record the acknowledgement before returning control to the dispatcher.
// A late completion on a detached subscription must match the exact turn.
func (c *Channel) recordCollaborationReply(ctx context.Context, p *proxy, thread string, turn map[string]any, completed bool) error {
	if p.actorKey != "internal:"+collaborationActor {
		return nil
	}
	p.mu.Lock()
	request := p.collaborationRequest
	p.mu.Unlock()
	id := stringValue(turn["id"])
	if request == "" || id == "" || thread == "" {
		return nil
	}
	if !completed {
		_, err := c.db.Exec(ctx, `UPDATE mira_collaboration_requests SET turn_id=$3
 WHERE id=$1 AND target_id=$2 AND status='dispatching' AND turn_id IS NULL`, request, thread, id)
		return err
	}
	status := stringValue(turn["status"])
	switch status {
	case "interrupted":
		status = "cancelled"
	case "failed", "completed":
	default:
		return nil
	}
	_, err := c.db.Exec(ctx, `UPDATE mira_collaboration_requests SET status=$4,payload=NULL,updated_at=now()
 WHERE id=$1 AND target_id=$2 AND turn_id=$3 AND status IN ('dispatching','running')`, request, thread, id, status)
	return err
}
