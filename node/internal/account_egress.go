package node

import (
	"context"
	"errors"
	"time"

	"github.com/ssine/mira/node/internal/accountegress"
)

func (client *controlClient) handleAccountEgress(params map[string]any) (any, error) {
	id, _ := params["nodeAccountId"].(string)
	if id == "" {
		return nil, errors.New("nodeAccountId is required")
	}
	action, _ := params["action"].(string)
	switch action {
	case "configure":
		spec, public, err := accountegress.ParsePublic(params["egress"])
		if err != nil {
			return nil, err
		}
		if _, err = client.egress.Configure(id, *spec); err != nil {
			return nil, err
		}
		return map[string]any{"configured": true, "egress": public}, nil
	case "delete":
		if err := client.egress.Delete(id); err != nil {
			return nil, err
		}
		return map[string]any{"configured": false}, nil
	case "status":
		return client.egress.Status(id)
	default:
		return nil, errors.New("unknown account egress action")
	}
}

func (client *controlClient) syncAccountConnections(ctx context.Context) {
	for ctx.Err() == nil {
		backlogged := false
		err := client.egress.SyncHistory(func(id string, records []accountegress.Connection) error {
			var reply struct{ Accepted int }
			if e := client.postJSON(ctx, "/v1/nodes/"+client.nodeID+"/account-connections/"+id, map[string]any{"records": records}, &reply); e != nil {
				return e
			}
			if reply.Accepted != len(records) {
				return errors.New("incomplete connection history acknowledgement")
			}
			if len(records) >= 64 {
				backlogged = true
			}
			return nil
		})
		interval := 15 * time.Second
		if err != nil {
			interval = time.Minute
		} else if backlogged {
			interval = time.Second
		}
		if !sleepContext(ctx, interval) {
			return
		}
	}
}
