package miraserver

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

var (
	agentPresetPattern = regexp.MustCompile(`(?i)^/v1/agent-presets/([0-9a-f-]{36})$`)
)

const (
	presetMaxCount     = 64
	presetMaxTargets   = 8
	presetMinTargets   = 2
	presetMaxNameRunes = 120
)

type agentPresetTarget struct {
	Engine        string `json:"engine"`
	NodeID        string `json:"nodeId,omitempty"`
	NodeAccountID string `json:"nodeAccountId"`
	Model         string `json:"model,omitempty"`
	Effort        string `json:"effort,omitempty"`
	Fast          bool   `json:"fast,omitempty"`
}

type agentPresetView struct {
	PresetID  string              `json:"presetId"`
	Name      string              `json:"name"`
	Targets   []agentPresetTarget `json:"targets"`
	CreatedAt string              `json:"createdAt"`
	UpdatedAt string              `json:"updatedAt"`
}

func validPresetEngine(engine string) bool {
	return engine == "codex" || engine == "claude" || engine == "antigravity"
}

func validateTargets(targets []agentPresetTarget, minTargets int) ([]agentPresetTarget, error) {
	if len(targets) < minTargets || len(targets) > presetMaxTargets {
		if minTargets > 0 {
			return nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "targets must contain between 2 and 8 entries"}
		}
		return nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "targets must contain at most 8 entries"}
	}
	cleaned := make([]agentPresetTarget, 0, len(targets))
	for _, target := range targets {
		engine := strings.ToLower(strings.TrimSpace(target.Engine))
		if !validPresetEngine(engine) {
			return nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "target engine must be codex, claude or antigravity"}
		}
		nodeID := strings.ToLower(strings.TrimSpace(target.NodeID))
		if nodeID != "" && !claudeUUID(nodeID) {
			return nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "target nodeId must be a UUID"}
		}
		accountID := strings.TrimSpace(stringsNoNUL(target.NodeAccountID))
		if len(accountID) > 128 || (accountID != "" && accountID != "claude-default" && !claudeUUID(accountID)) {
			return nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "invalid target nodeAccountId"}
		}
		model := strings.TrimSpace(stringsNoNUL(target.Model))
		effort := strings.TrimSpace(stringsNoNUL(target.Effort))
		if len(model) > 256 || len(effort) > 64 {
			return nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "target model or effort is too long"}
		}
		cleaned = append(cleaned, agentPresetTarget{
			Engine:        engine,
			NodeID:        nodeID,
			NodeAccountID: accountID,
			Model:         model,
			Effort:        effort,
			Fast:          target.Fast,
		})
	}
	return cleaned, nil
}

func validateAgentPreset(name string, targets []agentPresetTarget) (string, []agentPresetTarget, error) {
	cleanName := strings.TrimSpace(stringsNoNUL(name))
	if runes := utf8.RuneCountInString(cleanName); runes < 1 || runes > presetMaxNameRunes {
		return "", nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "preset name must be between 1 and 120 characters"}
	}
	for _, r := range cleanName {
		if r < 0x20 || r == 0x7f {
			return "", nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "preset name contains invalid control characters"}
		}
	}
	cleaned, err := validateTargets(targets, presetMinTargets)
	if err != nil {
		return "", nil, err
	}
	return cleanName, cleaned, nil
}

func (server *Server) routeAgentPresets(ctx context.Context, response http.ResponseWriter, request *http.Request) (bool, error) {
	path := request.URL.Path
	if path == "/v1/agent-presets" {
		switch request.Method {
		case http.MethodGet:
			return true, server.listAgentPresets(ctx, response, request)
		case http.MethodPost:
			return true, server.createAgentPreset(ctx, response, request)
		default:
			return true, foundation.WriteErrorJSON(response, 405, "GET or POST required", "method_not_allowed")
		}
	}
	if match := pathMatch(agentPresetPattern, path); match != nil {
		if request.Method != http.MethodDelete {
			return true, foundation.WriteErrorJSON(response, 405, "DELETE required", "method_not_allowed")
		}
		return true, server.deleteAgentPreset(ctx, response, request, strings.ToLower(match[1]))
	}
	return false, nil
}

func (server *Server) listAgentPresets(ctx context.Context, response http.ResponseWriter, request *http.Request) error {
	principal, err := server.authorize(ctx, response, request, "trusted", authOptions{ClientType: "cli"})
	if err != nil || principal == nil {
		return err
	}
	rows, err := server.pool.Query(ctx, `SELECT preset_id::text, name, targets, created_at, updated_at
	  FROM mira_agent_presets ORDER BY created_at ASC, preset_id ASC LIMIT $1`, presetMaxCount)
	if err != nil {
		return err
	}
	defer rows.Close()
	presets := []agentPresetView{}
	for rows.Next() {
		var preset agentPresetView
		var rawTargets []byte
		var createdAt, updatedAt time.Time
		if err := rows.Scan(&preset.PresetID, &preset.Name, &rawTargets, &createdAt, &updatedAt); err != nil {
			return err
		}
		if err := json.Unmarshal(rawTargets, &preset.Targets); err != nil {
			preset.Targets = []agentPresetTarget{}
		}
		preset.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
		preset.UpdatedAt = updatedAt.UTC().Format(time.RFC3339Nano)
		presets = append(presets, preset)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return writeJSON(response, 200, map[string]any{"data": presets})
}

func (server *Server) createAgentPreset(ctx context.Context, response http.ResponseWriter, request *http.Request) error {
	principal, err := server.authorize(ctx, response, request, "admin", authOptions{CSRF: true})
	if err != nil || principal == nil {
		return err
	}
	var body struct {
		PresetID string              `json:"presetId"`
		Name     string              `json:"name"`
		Targets  []agentPresetTarget `json:"targets"`
	}
	if err := foundation.ReadJSON(request, &body, 32<<10); err != nil {
		return err
	}
	name, targets, err := validateAgentPreset(body.Name, body.Targets)
	if err != nil {
		return err
	}
	presetID := strings.ToLower(strings.TrimSpace(body.PresetID))
	if presetID == "" {
		presetID = uuid.NewString()
	} else if !claudeUUID(presetID) {
		return &HTTPError{Status: 400, Code: "invalid_request", Message: "presetId must be a UUID"}
	}
	encodedTargets, err := json.Marshal(targets)
	if err != nil {
		return err
	}
	var count int
	if err := server.pool.QueryRow(ctx, `SELECT count(*) FROM mira_agent_presets WHERE preset_id <> $1::uuid`, presetID).Scan(&count); err != nil {
		return err
	}
	if count >= presetMaxCount {
		return &HTTPError{Status: 409, Code: "preset_limit_reached", Message: "at most 64 agent presets may be saved"}
	}
	var createdAt, updatedAt time.Time
	if err := server.pool.QueryRow(ctx, `INSERT INTO mira_agent_presets(preset_id,name,targets)
	  VALUES($1::uuid,$2,$3::jsonb)
	  ON CONFLICT(preset_id) DO UPDATE SET name=EXCLUDED.name, targets=EXCLUDED.targets, updated_at=NOW()
	  RETURNING created_at, updated_at`, presetID, name, encodedTargets).Scan(&createdAt, &updatedAt); err != nil {
		return err
	}
	return writeJSON(response, 201, agentPresetView{
		PresetID:  presetID,
		Name:      name,
		Targets:   targets,
		CreatedAt: createdAt.UTC().Format(time.RFC3339Nano),
		UpdatedAt: updatedAt.UTC().Format(time.RFC3339Nano),
	})
}

func (server *Server) deleteAgentPreset(ctx context.Context, response http.ResponseWriter, request *http.Request, presetID string) error {
	principal, err := server.authorize(ctx, response, request, "admin", authOptions{CSRF: true})
	if err != nil || principal == nil {
		return err
	}
	tag, err := server.pool.Exec(ctx, `DELETE FROM mira_agent_presets WHERE preset_id=$1::uuid`, presetID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return foundation.WriteErrorJSON(response, 404, "agent preset not found", "not_found")
	}
	return writeJSON(response, 200, map[string]any{"deleted": true, "presetId": presetID})
}
