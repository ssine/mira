package miraserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type botView struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Kind   string `json:"kind"` // file, site, url
	NodeID string `json:"nodeId,omitempty"`
	Path   string `json:"path,omitempty"`
	SiteID string `json:"siteId,omitempty"`
	URL    string `json:"url,omitempty"`
}

func validBotLabel(value string) bool {
	return strings.TrimSpace(value) != "" && len([]rune(value)) <= 120 && !strings.ContainsAny(value, "\x00\r\n")
}

// Match the case-insensitive decoding rules of encoding/json.
func hasBotField(fields map[string]json.RawMessage, keys ...string) bool {
	for name := range fields {
		for _, key := range keys {
			if strings.EqualFold(name, key) {
				return true
			}
		}
	}
	return false
}

func (s *Server) validateBot(ctx context.Context, tx pgx.Tx, b *botRecord, fields map[string]json.RawMessage) error {
	b.Name = strings.TrimSpace(b.Name)
	if !botSlug.MatchString(b.Slug) || claudeUUID(b.Slug) || slices.Contains([]string{"self", "items", "decisions", "automations", "runs"}, b.Slug) {
		return botError(400, "Choose a unique lowercase slug of up to 64 letters, numbers, underscores or hyphens")
	}
	if !validBotLabel(b.Name) || len(b.Description) > 4096 || len(b.Instructions) > 32768 || strings.ContainsRune(b.Description+b.Instructions, 0) {
		return botError(400, "Invalid Bot name, description or instructions")
	}
	if !slices.Contains([]string{"active", "paused", "archived"}, b.Status) {
		return botError(400, "Invalid Bot status")
	}
	if len(b.ContextFiles) > 32 {
		return botError(400, "Too many context files")
	}
	for _, path := range b.ContextFiles {
		if strings.TrimSpace(path) == "" || len(path) > 4096 || strings.ContainsAny(path, "\x00\r\n") {
			return botError(400, "Invalid context file path")
		}
	}
	// Status changes must still work after an account, template or Node is retired.
	if b.Revision == 0 || hasBotField(fields, "defaultAgent", "cwd") {
		if err := s.validateBotAgent(ctx, tx, &b.DefaultAgent, b.Cwd); err != nil {
			return err
		}
	}
	if hasBotField(fields, "templateId", "presetId") {
		if _, err := botTemplate(ctx, tx, b); err != nil {
			return err
		}
	}
	if hasBotField(fields, "views") {
		return s.validateBotViews(ctx, tx, b.Views)
	}
	return nil
}

func (s *Server) validateBotAgent(ctx context.Context, tx pgx.Tx, a *agentPresetTarget, cwd string) error {
	targets, err := validateTargets([]agentPresetTarget{*a}, 1)
	if err != nil {
		return err
	}
	*a = targets[0]
	if a.NodeID == "" {
		return botError(400, "Choose an execution Node")
	}
	n, err := s.nodes.GetWithQuery(ctx, tx, a.NodeID, false)
	if err != nil {
		return err
	}
	if n == nil || !claudeCwd(cwd, n.Platform) {
		return botError(400, "Choose an approved Node and an absolute cwd on it")
	}
	if a.Engine == "claude" && a.NodeAccountID == "claude-default" {
		a.NodeAccountID = ""
	}
	if a.NodeAccountID == "" && a.Engine != "antigravity" {
		return nil
	}
	if !claudeUUID(a.NodeAccountID) {
		return botError(400, "Choose an account for the selected engine")
	}
	var valid bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(
        SELECT 1 FROM mira_node_codex_accounts WHERE $1='codex' AND node_id=$2 AND node_account_id=$3 AND enabled AND deleted_at IS NULL
        UNION ALL SELECT 1 FROM mira_claude_accounts WHERE $1='claude' AND node_id=$2 AND node_account_id=$3 AND enabled AND configured AND deleted_at IS NULL
        UNION ALL SELECT 1 FROM mira_agy_accounts WHERE $1='antigravity' AND node_id=$2 AND node_account_id=$3 AND enabled AND configured AND deleted_at IS NULL)`,
		a.Engine, a.NodeID, a.NodeAccountID).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return botError(400, "No matching enabled account on the execution Node")
	}
	return nil
}

// Resolve names to stable IDs on configuration. New conversations snapshot the
// current template and numbered participants. A preset alone is an optional
// team, never an instruction to delegate the same job to everyone.
func botTemplate(ctx context.Context, tx pgx.Tx, b *botRecord) (*collaborationTemplateSpec, error) {
	if len(b.TemplateID) > 512 || len(b.PresetID) > 512 || strings.ContainsRune(b.TemplateID+b.PresetID, 0) {
		return nil, botError(400, "Invalid template or preset selector")
	}
	if b.TemplateID == "" && b.PresetID == "" {
		return nil, nil
	}
	var spec collaborationTemplateSpec
	switch {
	case b.TemplateID == "":
		spec.Name, spec.Body = "动态协作", "你可以调用以下 Agent 参与调研与协作：{{selected_agents}}"
	case b.TemplateID == "auto" || b.TemplateID == "自动协作":
		b.TemplateID = "auto"
		spec.Name, spec.Body = "自动协作", collaborationPrompt
	default:
		err := tx.QueryRow(ctx, `SELECT id::text,name,prompt FROM mira_prompt_templates
            WHERE id::text=lower($1) OR lower(name)=lower($1) ORDER BY (id::text=lower($1)) DESC,updated_at DESC LIMIT 1`, b.TemplateID).Scan(&b.TemplateID, &spec.Name, &spec.Body)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, botError(404, "Bot template not found")
		}
		if err != nil {
			return nil, err
		}
	}
	if b.PresetID != "" {
		var targets []agentPresetTarget
		err := tx.QueryRow(ctx, `SELECT preset_id::text,targets FROM mira_agent_presets
            WHERE preset_id::text=lower($1) OR lower(name)=lower($1) ORDER BY (preset_id::text=lower($1)) DESC,updated_at DESC LIMIT 1`, b.PresetID).Scan(&b.PresetID, &targets)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, botError(404, "Bot preset not found")
		}
		if err != nil {
			return nil, err
		}
		spec.Targets, err = validateTargets(targets, presetMinTargets)
		if err != nil {
			return nil, err
		}
		for i := range spec.Targets {
			if spec.Targets[i].NodeAccountID == "claude-default" {
				spec.Targets[i].NodeAccountID = ""
			}
		}
		if b.TemplateID != "" && strings.Contains(spec.Body, "{{selected_agents}}") {
			spec.TopicID = uuid.NewString()
		}
	}
	if _, err := renderPrompt(promptConfiguration{Name: spec.Name, Prompt: spec.Body, Targets: spec.Targets, Cwd: b.Cwd, TopicID: spec.TopicID}); err != nil {
		return nil, err
	}
	return &spec, nil
}

func (s *Server) editBotViews(ctx context.Context, tx pgx.Tx, b *botRecord, method string, op botOperation) error {
	switch method {
	case "POST":
		var view botView
		if err := op.decode(&view); err != nil {
			return err
		}
		if view.ID == "" {
			view.ID = uuid.NewString()
		}
		if err := s.validateBotViews(ctx, tx, []botView{view}); err != nil {
			return err
		}
		if len(b.Views) >= 64 {
			return botError(400, "Too many Bot views")
		}
		for _, old := range b.Views {
			if old.ID == view.ID {
				return botError(409, "View ID already in use")
			}
		}
		b.Views = append(b.Views, view)
	case "DELETE":
		var remove struct {
			ID string `json:"id"`
		}
		if err := op.decode(&remove); err != nil {
			return err
		}
		index := slices.IndexFunc(b.Views, func(v botView) bool { return v.ID == remove.ID })
		if index < 0 {
			return botError(404, "Bot view not found")
		}
		b.Views = slices.Delete(b.Views, index, index+1)
	case "PUT":
		if op.Revision == nil || op.Fields["views"] == nil {
			return botError(400, "Provide views and expectedRevision")
		}
		var replace struct {
			Views []botView `json:"views"`
		}
		if err := op.decode(&replace); err != nil {
			return err
		}
		if err := s.validateBotViews(ctx, tx, replace.Views); err != nil {
			return err
		}
		b.Views = replace.Views
	}
	return nil
}

func (s *Server) validateBotViews(ctx context.Context, tx pgx.Tx, views []botView) error {
	if len(views) > 64 {
		return botError(400, "Too many Bot views")
	}
	seen := map[string]bool{}
	for i := range views {
		v := &views[i]
		if v.ID == "" {
			v.ID = uuid.NewString()
		}
		if !claudeUUID(v.ID) || seen[v.ID] || !validBotLabel(v.Name) {
			return botError(400, "Invalid or duplicate view ID or missing name")
		}
		seen[v.ID] = true
		switch v.Kind {
		case "file":
			if !claudeUUID(v.NodeID) || v.SiteID != "" || v.URL != "" {
				return botError(400, "File views require a Node and path")
			}
			n, err := s.nodes.GetWithQuery(ctx, tx, v.NodeID, false)
			if err != nil {
				return err
			}
			if n == nil || !claudeCwd(v.Path, n.Platform) {
				return botError(400, "Choose an approved Node and absolute file path")
			}
		case "site":
			if !claudeUUID(v.SiteID) || v.NodeID != "" || v.URL != "" || len(v.Path) > 4096 || strings.ContainsAny(v.Path, "\\\r\n\x00") || v.Path != "" && (!strings.HasPrefix(v.Path, "/") || strings.HasPrefix(v.Path, "//")) {
				return botError(400, "Site views require a site UUID and optional absolute URL path")
			}
			var exists bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM mira_port_sites WHERE site_id=$1 AND deleted_at IS NULL)", v.SiteID).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return botError(404, "Port site not found")
			}
		case "url":
			u, err := url.Parse(v.URL)
			if err != nil || len(v.URL) > 4096 || u.User != nil || u.Hostname() == "" || u.Scheme != "https" && u.Scheme != "http" || v.NodeID != "" || v.SiteID != "" || v.Path != "" {
				return botError(400, "Use an HTTP(S) URL without credentials")
			}
		default:
			return botError(400, "Choose file, site or url for view kind")
		}
	}
	return nil
}
