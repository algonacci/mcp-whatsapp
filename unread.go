package main

import (
	"context"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

const unreadSchema = `
CREATE TABLE IF NOT EXISTS message_read_state (
	chat_jid TEXT NOT NULL, message_id TEXT NOT NULL, unread INTEGER NOT NULL,
	mentioned INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(chat_jid, message_id)
);
CREATE TABLE IF NOT EXISTS chat_read_cutoffs (chat_jid TEXT PRIMARY KEY, through_timestamp INTEGER NOT NULL);
`

func (s *Store) observeIncoming(ctx context.Context, chat, id string, mentioned bool) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO message_read_state (chat_jid,message_id,unread,mentioned) VALUES (?,?,1,?)
		ON CONFLICT(chat_jid,message_id) DO UPDATE SET mentioned=MAX(mentioned,excluded.mentioned)`, chat, id, mentioned)
	return err
}

func (s *Store) recordReadIDs(ctx context.Context, chat string, ids []types.MessageID) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `INSERT INTO message_read_state (chat_jid,message_id,unread) VALUES (?,?,0)
			ON CONFLICT(chat_jid,message_id) DO UPDATE SET unread=0`, chat, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) recordReadThrough(ctx context.Context, chat string, timestamp int64) error {
	if timestamp <= 0 {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO chat_read_cutoffs VALUES (?,?)
		ON CONFLICT(chat_jid) DO UPDATE SET through_timestamp=MAX(through_timestamp,excluded.through_timestamp)`, chat, timestamp)
	return err
}

func (s *Store) unreadCounts(ctx context.Context, chat string) (count, mentions int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(r.mentioned),0) FROM message_read_state r
		JOIN messages m ON m.chat_jid=r.chat_jid AND m.id=r.message_id
		LEFT JOIN chat_read_cutoffs c ON c.chat_jid=m.chat_jid
		WHERE r.chat_jid=? AND r.unread=1 AND m.deleted=0 AND m.is_from_me=0
		AND (c.through_timestamp IS NULL OR m.timestamp>c.through_timestamp)`, chat).Scan(&count, &mentions)
	return
}

func (h *Handler) mentionedSelf(ctx context.Context, jids []string) bool {
	if len(jids) == 0 {
		return false
	}
	own := h.ownJID()
	if own.User == "" {
		return false
	}
	phone := h.resolvePN(ctx, own, types.EmptyJID)
	for _, jid := range jids {
		if parsed, err := types.ParseJID(jid); err == nil && h.resolvePN(ctx, parsed, types.EmptyJID) == phone {
			return true
		}
	}
	return false
}

func (h *Handler) observeOwnReceipt(ctx context.Context, evt *events.Receipt) {
	if !evt.IsFromMe || (evt.Type != types.ReceiptTypeRead && evt.Type != types.ReceiptTypeReadSelf) || h.chatBlocked(evt.Chat.String()) {
		return
	}
	if err := h.store.recordReadIDs(ctx, evt.Chat.String(), evt.MessageIDs); err != nil {
		h.log.Warnf("store read receipt: %v", err)
	}
}
