package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	waHistory "go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

const backfillSchema = `
CREATE TABLE IF NOT EXISTS history_requests (
	id TEXT PRIMARY KEY, chat_jid TEXT NOT NULL, anchor_time INTEGER NOT NULL,
	max_messages INTEGER NOT NULL, expires_ms INTEGER NOT NULL
);
`

type backfillIn struct {
	ChatJID string `json:"chat_jid" jsonschema:"exact stored chat JID"`
	Count   int    `json:"count" jsonschema:"number of older messages, from 1 to 50"`
}

func (h *Handler) toolBackfill(ctx context.Context, _ *mcp.CallToolRequest, in backfillIn) (*mcp.CallToolResult, any, error) {
	chat, err := types.ParseJID(in.ChatJID)
	if err != nil {
		return fail("invalid chat JID")
	}
	result, err := h.requestAdvanced(ctx, advancedRequest{Action: "backfill", Chat: chat, Count: in.Count})
	if err != nil {
		return fail("%v", err)
	}
	return ok(result)
}

func (h *Handler) requestHistory(parent context.Context, chat types.JID, count int) (map[string]any, error) {
	if count < 1 || count > 50 {
		return nil, fmt.Errorf("count must be between 1 and 50")
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	info := types.MessageInfo{MessageSource: types.MessageSource{Chat: chat}}
	var ts int64
	err := h.store.db.QueryRowContext(ctx, `SELECT id,timestamp,is_from_me FROM messages
		WHERE chat_jid=? AND deleted=0 AND timestamp>0 ORDER BY timestamp,rowid LIMIT 1`, chat.String()).Scan(&info.ID, &ts, &info.IsFromMe)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("the chat has no stored history anchor")
	}
	if err != nil {
		return nil, err
	}
	info.Timestamp = time.Unix(ts, 0)
	now := time.Now()
	if err := h.store.claimAdvanced(ctx, "backfill", 1, now); err != nil {
		return nil, err
	}
	if _, err := h.store.db.ExecContext(ctx, `DELETE FROM history_requests WHERE expires_ms<=?`, now.UnixMilli()); err != nil {
		return nil, err
	}
	id := h.wa().GenerateMessageID()
	r, err := h.store.db.ExecContext(ctx, `INSERT INTO history_requests SELECT ?,?,?,?,?
		WHERE NOT EXISTS(SELECT 1 FROM history_requests WHERE expires_ms>?)`, id, chat.String(), ts, count, now.Add(2*time.Minute).UnixMilli(), now.UnixMilli())
	if err != nil {
		return nil, err
	}
	if n, err := r.RowsAffected(); err != nil || n != 1 {
		return nil, fmt.Errorf("another history request is still pending")
	}
	_, err = h.net().SendMessage(ctx, h.ownJID(), h.wa().BuildHistorySyncRequest(&info, count), whatsmeow.SendRequestExtra{Peer: true, ID: id})
	if err != nil {
		return nil, fmt.Errorf("history request delivery is uncertain; check local history before retrying")
	}
	h.log.Infof("[audit] requested older history for %s (%d messages)", chat, count)
	return map[string]any{"status": "requested", "request_id": id, "chat_jid": chat.String(), "count": count}, nil
}

type historyGrant struct {
	chat   string
	before int64
	count  int
}

func (h *Handler) historyGrant(ctx context.Context, evt *events.HistorySync) (grant historyGrant, requested bool) {
	kind := evt.Data.GetSyncType()
	note := evt.Notification
	if kind != waHistory.HistorySync_ON_DEMAND && kind != waHistory.HistorySync_RECENT_CONVERSATIONS_ON_DEMAND && note.GetSyncType() != waE2E.HistorySyncType_ON_DEMAND && note.GetSyncType() != waE2E.HistorySyncType_RECENT_CONVERSATIONS_ON_DEMAND {
		return grant, false
	}
	if kind != waHistory.HistorySync_ON_DEMAND {
		return grant, true
	}
	for _, id := range []string{note.GetOriginalMessageID(), note.GetPeerDataRequestSessionID()} {
		if id == "" {
			continue
		}
		var candidate historyGrant
		err := h.store.db.QueryRowContext(ctx, `SELECT chat_jid,anchor_time,max_messages FROM history_requests WHERE id=? AND expires_ms>?`, id, time.Now().UnixMilli()).Scan(&candidate.chat, &candidate.before, &candidate.count)
		if err != nil {
			continue
		}
		jid, err := types.ParseJID(candidate.chat)
		if err != nil || h.cfg.authorizeAdvanced(jid) != nil {
			return grant, true
		}
		for _, conv := range evt.Data.GetConversations() {
			if conv.GetID() != candidate.chat {
				continue
			}
			r, err := h.store.db.ExecContext(ctx, `DELETE FROM history_requests WHERE id=?`, id)
			if err == nil {
				if n, _ := r.RowsAffected(); n == 1 {
					return candidate, true
				}
			}
			return grant, true
		}
	}
	return grant, true
}
