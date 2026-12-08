package main

import (
	"bytes"
	"compress/zlib"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	waHistory "go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

const backfillSchema = `
CREATE TABLE IF NOT EXISTS history_requests (
	id TEXT PRIMARY KEY, chat_jid TEXT NOT NULL, anchor_time INTEGER NOT NULL,
	max_messages INTEGER NOT NULL, expires_ms INTEGER NOT NULL, downloading INTEGER NOT NULL DEFAULT 0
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
	r, err := h.store.db.ExecContext(ctx, `INSERT INTO history_requests (id,chat_jid,anchor_time,max_messages,expires_ms) SELECT ?,?,?,?,?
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

func historyWasRequested(note *waE2E.HistorySyncNotification) bool {
	return note.GetSyncType() == waE2E.HistorySyncType_ON_DEMAND || note.GetSyncType() == waE2E.HistorySyncType_RECENT_CONVERSATIONS_ON_DEMAND || note.GetFullHistorySyncOnDemandRequestMetadata() != nil
}

func (h *Handler) claimHistoryDownload(ctx context.Context, note *waE2E.HistorySyncNotification) (string, historyGrant) {
	if note.GetSyncType() != waE2E.HistorySyncType_ON_DEMAND || note.GetFullHistorySyncOnDemandRequestMetadata() != nil {
		return "", historyGrant{}
	}
	for _, id := range []string{note.GetOriginalMessageID(), note.GetPeerDataRequestSessionID()} {
		if id == "" {
			continue
		}
		var candidate historyGrant
		now := time.Now()
		err := h.store.db.QueryRowContext(ctx, `SELECT chat_jid,anchor_time,max_messages FROM history_requests WHERE id=? AND expires_ms>? AND downloading=0`, id, now.UnixMilli()).Scan(&candidate.chat, &candidate.before, &candidate.count)
		if err != nil {
			continue
		}
		jid, err := types.ParseJID(candidate.chat)
		if err != nil || h.cfg.authorizeAdvanced(jid) != nil {
			return "", historyGrant{}
		}
		r, err := h.store.db.ExecContext(ctx, `UPDATE history_requests SET downloading=1,expires_ms=MAX(expires_ms,?) WHERE id=? AND expires_ms>? AND downloading=0`, now.Add(30*time.Second).UnixMilli(), id, now.UnixMilli())
		if err == nil {
			if n, _ := r.RowsAffected(); n == 1 {
				return id, candidate
			}
		}
	}
	return "", historyGrant{}
}

func (h *Handler) finishHistoryDownload(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := h.store.db.ExecContext(ctx, `DELETE FROM history_requests WHERE id=?`, id); err != nil {
		h.log.Debugf("history request cleanup deferred to expiry")
	}
}

func (h *Handler) processHistoryNotification(ctx context.Context, client *whatsmeow.Client, evt *events.Message) {
	if !evt.Info.IsFromMe {
		return
	}
	note := evt.Message.GetProtocolMessage().GetHistorySyncNotification()
	if !historyWasRequested(note) {
		// Keep the existing WhatsApp bootstrap/app-state storage path for ordinary sync.
		if err := client.SendProtocolMessageReceipt(ctx, evt.Info.ID, types.ReceiptTypeHistorySync); err != nil {
			h.log.Debugf("history acknowledgement failed")
		}
		data, err := client.DownloadHistorySync(ctx, note, true)
		if err != nil {
			h.log.Warnf("ordinary history download failed")
			return
		}
		h.handleHistorySync(&events.HistorySync{Data: data, Notification: note})
		return
	}
	id, grant := h.claimHistoryDownload(ctx, note)
	if id == "" {
		return
	}
	defer h.finishHistoryDownload(id)
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if err := client.SendProtocolMessageReceipt(ctx, evt.Info.ID, types.ReceiptTypeHistorySync); err != nil {
		h.log.Debugf("backfill acknowledgement failed")
	}
	data, err := h.downloadBoundedHistory(ctx, note)
	if err != nil {
		h.log.Warnf("backfill response could not be imported")
		return
	}
	if data.GetSyncType() == waHistory.HistorySync_ON_DEMAND {
		h.ingestHistory(ctx, data, grant)
	}
}

const compressedHistoryLimit = 8 * 1024 * 1024
const expandedHistoryLimit = 32 * 1024 * 1024

func (h *Handler) downloadBoundedHistory(ctx context.Context, note *waE2E.HistorySyncNotification) (*waHistory.HistorySync, error) {
	if note.GetFileLength() > compressedHistoryLimit {
		return nil, fmt.Errorf("backfill is too large")
	}
	data := note.GetInitialHistBootstrapInlinePayload()
	if len(data) == 0 {
		var err error
		data, err = h.net().Download(ctx, note)
		if err != nil {
			return nil, err
		}
	}
	if len(data) > compressedHistoryLimit {
		return nil, fmt.Errorf("backfill is too large")
	}
	r, err := zlib.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	data, err = io.ReadAll(io.LimitReader(r, expandedHistoryLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > expandedHistoryLimit {
		return nil, fmt.Errorf("expanded backfill is too large")
	}
	var history waHistory.HistorySync
	if err := proto.Unmarshal(data, &history); err != nil {
		return nil, err
	}
	return &history, nil
}
