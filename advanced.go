package main

import (
	"context"
	"fmt"
	"time"

	"go.mau.fi/whatsmeow/types"
)

const advancedSchema = `
CREATE TABLE IF NOT EXISTS advanced_quota (bucket TEXT NOT NULL, started_ms INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS advanced_quota_window ON advanced_quota(bucket,started_ms);
`

type advancedRequest struct {
	Action       string      `json:"action"`
	Chat         types.JID   `json:"chat"`
	Count        int         `json:"count,omitempty"`
	Question     string      `json:"question,omitempty"`
	Options      []string    `json:"options,omitempty"`
	Text         string      `json:"text,omitempty"`
	Participants []types.JID `json:"participants,omitempty"`
	Grant        string      `json:"grant,omitempty"`
}

func (c Config) authorizeAdvanced(chat types.JID) error {
	if !c.Advanced || c.ReadOnly {
		return fmt.Errorf("advanced WhatsApp operations require MCP_WHATSAPP_ENABLE_ADVANCED and writable mode")
	}
	if chat.User == "" || !c.ChatAllowlist[chat.User] || !c.Allowlist[chat.User] {
		return fmt.Errorf("the target must be explicitly present in both WhatsApp allowlists")
	}
	switch chat.Server {
	case types.DefaultUserServer, types.HiddenUserServer, types.GroupServer:
		return nil
	default:
		return fmt.Errorf("unsupported WhatsApp target")
	}
}

func (h *Handler) requestAdvanced(ctx context.Context, req advancedRequest) (map[string]any, error) {
	if err := h.cfg.authorizeAdvanced(req.Chat); err != nil {
		return nil, err
	}
	if remote, ok := h.net().(*remoteNet); ok {
		resp, err := remote.call(ctx, rpcRequest{Op: "advanced", Advanced: &req}, 35*time.Second)
		return resp.Advanced, err
	}
	return h.executeAdvanced(ctx, req)
}

func (h *Handler) executeAdvanced(ctx context.Context, req advancedRequest) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := h.cfg.authorizeAdvanced(req.Chat); err != nil {
		return nil, err
	}
	if !h.net().IsConnected() || h.wa() == nil || h.ownJID().IsEmpty() {
		return nil, fmt.Errorf("no active WhatsApp leader")
	}
	switch req.Action {
	case "backfill":
		return h.requestHistory(ctx, req.Chat.ToNonAD(), req.Count)
	case "poll":
		return h.sendPoll(ctx, req)
	case "block_contact":
		return h.executeBlockContact(ctx, req)
	case "refresh_group":
		return h.refreshGroup(ctx, req.Chat.ToNonAD())
	case "rename", "topic", "leave", "add", "remove":
		return h.executeGroupAdmin(ctx, req)
	default:
		return nil, fmt.Errorf("unknown advanced operation")
	}
}

func (s *Store) claimAdvanced(ctx context.Context, bucket string, limit int, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM advanced_quota WHERE started_ms <= ?`, now.Add(-time.Minute).UnixMilli()); err != nil {
		return err
	}
	r, err := tx.ExecContext(ctx, `INSERT INTO advanced_quota (bucket, started_ms) SELECT ?, ?
		WHERE (SELECT count(*) FROM advanced_quota WHERE bucket=?) < ?`, bucket, now.UnixMilli(), bucket, limit)
	if err != nil {
		return err
	}
	count, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("advanced WhatsApp rate limit reached for %s", bucket)
	}
	return tx.Commit()
}
