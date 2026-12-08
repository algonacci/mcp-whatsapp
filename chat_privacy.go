package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

const chatPrivacySchema = `
CREATE TABLE IF NOT EXISTS chat_purges (chat_jid TEXT PRIMARY KEY, cutoff INTEGER NOT NULL);
CREATE TRIGGER IF NOT EXISTS ignore_purged_chat_history BEFORE INSERT ON messages
WHEN EXISTS (SELECT 1 FROM chat_purges WHERE chat_jid=NEW.chat_jid AND cutoff>=NEW.timestamp)
BEGIN SELECT RAISE(IGNORE); END;
`

var privacyTargetPattern = regexp.MustCompile(`^[0-9]+(?:-[0-9]+)?$`)

type chatPrivacyIn struct {
	ChatJID string `json:"chat_jid" jsonschema:"exact stored chat or contact JID"`
}

func parsePrivacyTarget(raw string) (types.JID, error) {
	j, err := types.ParseJID(raw)
	if err != nil || j.String() != raw || j != j.ToNonAD() || !privacyTargetPattern.MatchString(j.User) {
		return types.EmptyJID, fmt.Errorf("an exact chat or contact JID is required")
	}
	switch j.Server {
	case types.GroupServer, types.DefaultUserServer, types.HiddenUserServer:
		return j, nil
	}
	return types.EmptyJID, fmt.Errorf("unsupported WhatsApp chat type")
}

func (h *Handler) toolBlockContact(ctx context.Context, call *mcp.CallToolRequest, in chatPrivacyIn) (*mcp.CallToolResult, any, error) {
	jid, err := parsePrivacyTarget(in.ChatJID)
	if err != nil || jid.Server == types.GroupServer {
		return fail("an exact contact JID is required")
	}
	if err := h.cfg.authorizeAdvanced(jid); err != nil {
		return fail("%v", err)
	}
	req, prompt, err := h.confirmAction(ctx, call, advancedRequest{Action: "block_contact", Chat: jid}, "This changes the WhatsApp account's block list for this contact.")
	if err != nil {
		return fail("%v", err)
	}
	if prompt != nil {
		return prompt, nil, nil
	}
	out, err := h.requestAdvanced(ctx, req)
	if err != nil {
		return fail("%v", err)
	}
	return ok(out)
}

type blockNetwork interface {
	UpdateBlocklist(context.Context, types.JID, events.BlocklistChangeAction, string) (*types.Blocklist, error)
}

func (h *Handler) executeBlockContact(ctx context.Context, req advancedRequest) (map[string]any, error) {
	jid, err := parsePrivacyTarget(req.Chat.String())
	if err != nil || jid.Server == types.GroupServer {
		return nil, fmt.Errorf("an exact contact JID is required")
	}
	if h.resolvePN(ctx, jid, types.EmptyJID) == h.resolvePN(ctx, h.ownJID(), types.EmptyJID) {
		return nil, fmt.Errorf("the linked account cannot block itself")
	}
	if err := h.consumeApproval(ctx, req); err != nil {
		return nil, err
	}
	net, ok := h.net().(blockNetwork)
	if !ok {
		return nil, fmt.Errorf("leader does not support blocking contacts")
	}
	if err := h.store.claimAdvanced(ctx, "admin", 1, time.Now()); err != nil {
		return nil, err
	}
	_, err = net.UpdateBlocklist(ctx, jid, events.BlocklistChangeActionBlock, "")
	status := "confirmed"
	if err != nil {
		status = "uncertain"
	}
	h.log.Infof("[audit] block contact %s: %s", jid, status)
	return map[string]any{"chat_jid": jid.String(), "status": status}, nil
}

func (h *Handler) toolDeleteLocalChat(ctx context.Context, call *mcp.CallToolRequest, in chatPrivacyIn) (*mcp.CallToolResult, any, error) {
	jid, err := parsePrivacyTarget(in.ChatJID)
	if err != nil || h.cfg.ReadOnly || h.chatBlocked(jid.String()) {
		return fail("an allowed local chat and writable mode are required")
	}
	var known bool
	if err := h.store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM chats WHERE jid=? UNION ALL SELECT 1 FROM messages WHERE chat_jid=? UNION ALL SELECT 1 FROM group_cache WHERE chat_jid=? UNION ALL SELECT 1 FROM chat_purges WHERE chat_jid=?)`, jid.String(), jid.String(), jid.String(), jid.String()).Scan(&known); err != nil {
		return fail("local chat lookup failed")
	}
	if !known {
		return fail("chat was not found in this local profile")
	}
	req, prompt, err := h.confirmAction(ctx, call, advancedRequest{Action: "delete_local_chat", Chat: jid}, "Delete the local chat, messages, transcriptions, unread state, and attachment cache. WhatsApp and previously exported copies are separate.")
	if err != nil {
		return fail("%v", err)
	}
	if prompt != nil {
		return prompt, nil, nil
	}
	if err := h.consumeApproval(ctx, req); err != nil {
		return fail("%v", err)
	}
	count, pending, err := h.purgeLocalChat(ctx, jid, time.Now().Unix())
	if err != nil {
		return fail("local deletion could not finish: %v", err)
	}
	h.log.Infof("[audit] deleted local chat %s (%d messages)", jid, count)
	return ok(map[string]any{"chat_jid": jid.String(), "messages_removed": count, "media_cleanup_pending": pending})
}

func (h *Handler) purgeLocalChat(ctx context.Context, jid types.JID, cutoff int64) (int64, bool, error) {
	if _, err := parsePrivacyTarget(jid.String()); err != nil {
		return 0, false, err
	}
	chat := jid.String()
	base, err := filepath.Abs(h.cfg.StoreDir)
	if err != nil {
		return 0, false, err
	}
	mediaRoot := filepath.Join(base, "media")
	segment := sanitizePathSegment(chat)
	live := filepath.Join(mediaRoot, segment)
	if filepath.Dir(live) != mediaRoot || filepath.Dir(mediaRoot) != base {
		return 0, false, fmt.Errorf("invalid attachment cache path")
	}
	for _, dir := range []string{mediaRoot, live} {
		info, err := os.Lstat(dir)
		if err == nil && !info.IsDir() {
			return 0, false, fmt.Errorf("attachment cache path is not a real directory")
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, false, err
		}
	}
	tx, err := h.store.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO chat_purges VALUES (?,?) ON CONFLICT(chat_jid) DO UPDATE SET cutoff=MAX(cutoff,excluded.cutoff)`, chat, cutoff); err != nil {
		return 0, false, err
	}
	for _, table := range []string{"messages_fts", "message_transcripts", "message_read_state", "chat_read_cutoffs", "history_requests", "poll_votes", "polls", "group_cache"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE chat_jid=?`, chat); err != nil {
			return 0, false, err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM chats WHERE jid=?`, chat); err != nil {
		return 0, false, err
	}
	removed, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE chat_jid=?`, chat)
	if err != nil {
		return 0, false, err
	}
	count, err := removed.RowsAffected()
	if err != nil {
		return 0, false, err
	}
	var quarantined string
	prefix := ".purged-" + segment + "-"
	if _, err := os.Lstat(live); err == nil {
		quarantined, err = os.MkdirTemp(mediaRoot, prefix)
		if err != nil {
			return 0, false, err
		}
		if err := os.Rename(live, filepath.Join(quarantined, "cache")); err != nil {
			os.Remove(quarantined)
			return 0, false, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, false, err
	}
	if err := tx.Commit(); err != nil {
		if quarantined != "" {
			if restoreErr := os.Rename(filepath.Join(quarantined, "cache"), live); restoreErr != nil {
				return 0, false, errors.Join(err, restoreErr)
			}
			os.Remove(quarantined)
		}
		return 0, false, err
	}
	entries, err := os.ReadDir(mediaRoot)
	pending := err != nil && !errors.Is(err, os.ErrNotExist)
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		path := filepath.Join(mediaRoot, entry.Name())
		if filepath.Dir(path) != mediaRoot {
			pending = true
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			pending = true
		}
	}
	return count, pending, nil
}

func (s *Store) chatMessagePurged(ctx context.Context, chat string, ts int64) (bool, error) {
	var purged bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM chat_purges WHERE chat_jid=? AND cutoff>=?)`, chat, ts).Scan(&purged)
	return purged, err
}

func (s *Store) publishChatMedia(ctx context.Context, chat, id string, publish func() error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Hold the SQLite write lock against chat deletion until the cache file is published.
	r, err := tx.ExecContext(ctx, `UPDATE messages SET id=id WHERE chat_jid=? AND id=? AND deleted=0`, chat, id)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("message was deleted before its media was cached")
	}
	if err := publish(); err != nil {
		return err
	}
	return tx.Commit()
}
