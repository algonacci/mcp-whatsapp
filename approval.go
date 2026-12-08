package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const approvalSchema = `CREATE TABLE IF NOT EXISTS operator_approvals (token TEXT PRIMARY KEY, binding TEXT NOT NULL, expires_ms INTEGER NOT NULL);`

func approvalBinding(profile string, req advancedRequest) string {
	req.Grant = ""
	data, _ := json.Marshal(req)
	digest := sha256.Sum256(append(append([]byte(profile), 0), data...))
	return hex.EncodeToString(digest[:])
}

type approvalPrompt struct {
	session *mcp.ServerSession
	binding string
	expires time.Time
}
type approvalPrompts struct {
	mu      sync.Mutex
	pending map[string]approvalPrompt
}

func (p *approvalPrompts) add(id string, prompt approvalPrompt) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, old := range p.pending {
		if time.Now().After(old.expires) {
			delete(p.pending, key)
		}
	}
	if len(p.pending) >= 64 {
		return false
	}
	if p.pending == nil {
		p.pending = make(map[string]approvalPrompt)
	}
	p.pending[id] = prompt
	return true
}

func (p *approvalPrompts) consume(id string, session *mcp.ServerSession, binding string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	old, ok := p.pending[id]
	if !ok || old.session != session {
		return false
	}
	delete(p.pending, id)
	return old.binding == binding && time.Now().Before(old.expires)
}

func (h *Handler) confirmAction(ctx context.Context, call *mcp.CallToolRequest, req advancedRequest, detail string) (advancedRequest, *mcp.CallToolResult, error) {
	if h.cfg.ReadOnly || call == nil || call.Session == nil || call.Params == nil {
		return req, nil, fmt.Errorf("operator confirmation is required through a writable MCP host")
	}
	init := call.Session.InitializeParams()
	if init == nil || init.Capabilities == nil || init.Capabilities.Elicitation == nil || (init.Capabilities.Elicitation.Form == nil && init.Capabilities.Elicitation.URL != nil) {
		return req, nil, fmt.Errorf("an elicitation-capable MCP host is required")
	}
	profile := h.cfg.Profile
	if profile == "" {
		profile = "default"
	}
	form := &mcp.ElicitParams{Mode: "form", Message: fmt.Sprintf("Approve %s for %s in profile %s?\n%s", req.Action, req.Chat.String(), profile, detail), RequestedSchema: map[string]any{
		"type": "object", "properties": map[string]any{"approve": map[string]any{"type": "boolean", "title": "Approve this exact action"}}, "required": []string{"approve"},
	}}
	binding := approvalBinding(h.cfg.Profile, req)
	var res *mcp.ElicitResult
	var err error
	if init.ProtocolVersion >= "2026-07-28" {
		if call.Params.RequestState == "" {
			id := newRequestID()
			if !h.prompts.add(id, approvalPrompt{session: call.Session, binding: binding, expires: time.Now().Add(time.Minute)}) {
				return req, nil, fmt.Errorf("too many pending approval prompts")
			}
			return req, &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{"approval": form}, RequestState: id}, nil
		}
		if !h.prompts.consume(call.Params.RequestState, call.Session, binding) {
			return req, nil, fmt.Errorf("confirmation expired or does not match the exact action")
		}
		res, _ = call.Params.InputResponses["approval"].(*mcp.ElicitResult)
	} else {
		res, err = call.Session.Elicit(ctx, form)
	}
	if err != nil || res == nil || res.Action != "accept" || res.Content["approve"] != true {
		return req, nil, fmt.Errorf("operation requires explicit operator approval in an elicitation-capable MCP host")
	}
	if _, err := h.store.db.ExecContext(ctx, `DELETE FROM operator_approvals WHERE expires_ms<=?`, time.Now().UnixMilli()); err != nil {
		return req, nil, err
	}
	req.Grant = newRequestID()
	_, err = h.store.db.ExecContext(ctx, `INSERT INTO operator_approvals VALUES(?,?,?)`, req.Grant, approvalBinding(h.cfg.Profile, req), time.Now().Add(60*time.Second).UnixMilli())
	return req, nil, err
}

func (h *Handler) consumeApproval(ctx context.Context, req advancedRequest) error {
	if h.cfg.ReadOnly || req.Grant == "" {
		return fmt.Errorf("operator confirmation is required")
	}
	r, err := h.store.db.ExecContext(ctx, `DELETE FROM operator_approvals WHERE token=? AND binding=? AND expires_ms>?`, req.Grant, approvalBinding(h.cfg.Profile, req), time.Now().UnixMilli())
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("operator approval is absent, expired, or for a different action")
	}
	return nil
}
