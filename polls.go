package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

const pollSchema = `
CREATE TABLE IF NOT EXISTS polls (chat_jid TEXT NOT NULL, id TEXT NOT NULL, question TEXT NOT NULL, options_json TEXT NOT NULL,
	max_choices INTEGER NOT NULL, PRIMARY KEY(chat_jid,id));
CREATE TABLE IF NOT EXISTS poll_votes (chat_jid TEXT NOT NULL, poll_id TEXT NOT NULL, voter TEXT NOT NULL,
	update_id TEXT NOT NULL, timestamp_ms INTEGER NOT NULL, choices_json TEXT,
	PRIMARY KEY(chat_jid,poll_id,voter));
`

type sendPollIn struct {
	ChatJID    string   `json:"chat_jid" jsonschema:"one permitted destination chat"`
	Question   string   `json:"question"`
	Options    []string `json:"options" jsonschema:"2–12 distinct choices"`
	MaxChoices int      `json:"max_choices,omitempty" jsonschema:"maximum selections per voter; defaults to one"`
}

type pollTallyIn struct {
	ChatJID   string `json:"chat_jid"`
	MessageID string `json:"message_id"`
}

func (h *Handler) toolSendPoll(ctx context.Context, _ *mcp.CallToolRequest, in sendPollIn) (*mcp.CallToolResult, any, error) {
	jid, err := types.ParseJID(in.ChatJID)
	if err != nil {
		return fail("invalid chat JID")
	}
	out, err := h.requestAdvanced(ctx, advancedRequest{Action: "poll", Chat: jid, Question: in.Question, Options: in.Options, Count: in.MaxChoices})
	if err != nil {
		return fail("%v", err)
	}
	return ok(out)
}

func validatePoll(question string, options []string, count int) (string, []string, int, error) {
	question = strings.TrimSpace(question)
	if count == 0 {
		count = 1
	}
	if question == "" || utf8.RuneCountInString(question) > 255 || len(options) < 2 || len(options) > 12 || count < 1 || count > len(options) {
		return "", nil, 0, fmt.Errorf("provide a question, 2–12 options, and a valid selection count")
	}
	names := make([]string, 0, len(options))
	seen := map[string]bool{}
	for _, option := range options {
		option = strings.TrimSpace(option)
		folded := strings.ToLower(option)
		if option == "" || utf8.RuneCountInString(option) > 100 || seen[folded] {
			return "", nil, 0, fmt.Errorf("poll options must be nonempty, distinct and at most 100 characters")
		}
		names = append(names, option)
		seen[folded] = true
	}
	return question, names, count, nil
}

func (h *Handler) sendPoll(parent context.Context, req advancedRequest) (map[string]any, error) {
	q, options, count, err := validatePoll(req.Question, req.Options, req.Count)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	if err := h.store.claimAdvanced(ctx, "poll", 3, time.Now()); err != nil {
		return nil, err
	}
	if !h.claimSendSlot() {
		return nil, fmt.Errorf("general WhatsApp send rate limit reached")
	}
	msg := h.wa().BuildPollCreation(q, options, count)
	resp, err := h.net().SendMessage(ctx, req.Chat.ToNonAD(), msg)
	if err != nil {
		return nil, fmt.Errorf("poll delivery is uncertain; check the chat before retrying")
	}
	if resp.Chat.IsEmpty() {
		resp.Chat = req.Chat.ToNonAD()
	}
	if _, err := h.storeOutgoing(resp, q, "poll", "", "", ""); err != nil {
		return nil, err
	}
	if err := h.store.recordPoll(ctx, resp.Chat.String(), resp.ID, msg.GetPollCreationMessage()); err != nil {
		return nil, fmt.Errorf("poll sent but local poll metadata could not be saved")
	}
	return map[string]any{"status": "sent", "chat_jid": resp.Chat.String(), "message_id": resp.ID}, nil
}

func pollCreation(msg *waE2E.Message) *waE2E.PollCreationMessage {
	if wrapped := msg.GetDeviceSentMessage(); wrapped != nil {
		return pollCreation(wrapped.GetMessage())
	}
	for _, poll := range []*waE2E.PollCreationMessage{msg.GetPollCreationMessage(), msg.GetPollCreationMessageV2(), msg.GetPollCreationMessageV3(), msg.GetPollCreationMessageV5(), msg.GetPollCreationMessageV6()} {
		if poll != nil {
			return poll
		}
	}
	if wrapped := msg.GetPollCreationMessageV4(); wrapped != nil {
		return pollCreation(wrapped.GetMessage())
	}
	return nil
}

func (s *Store) recordPoll(ctx context.Context, chat, id string, poll *waE2E.PollCreationMessage) error {
	options := make([]string, 0, len(poll.GetOptions()))
	for _, option := range poll.GetOptions() {
		options = append(options, option.GetOptionName())
	}
	if len(options) < 2 || len(options) > 12 {
		return nil
	}
	data, err := json.Marshal(options)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO polls VALUES(?,?,?,?,?) ON CONFLICT(chat_jid,id) DO NOTHING`, chat, id, poll.GetName(), string(data), poll.GetSelectableOptionsCount())
	return err
}

func (s *Store) recordPollVote(ctx context.Context, chat, poll, voter, update string, ts int64, choices []byte) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO poll_votes SELECT ?,?,?,?,?,? WHERE EXISTS(SELECT 1 FROM polls WHERE chat_jid=? AND id=?)
		ON CONFLICT(chat_jid,poll_id,voter) DO UPDATE SET update_id=excluded.update_id,timestamp_ms=excluded.timestamp_ms,choices_json=excluded.choices_json
		WHERE (excluded.timestamp_ms,excluded.update_id)>(poll_votes.timestamp_ms,poll_votes.update_id)`, chat, poll, voter, update, ts, choices, chat, poll)
	return err
}

func (h *Handler) observePollVote(ctx context.Context, evt *events.Message, update *waE2E.PollUpdateMessage) {
	jid := evt.Info.Chat.ToNonAD().String()
	key := update.GetPollCreationMessageKey()
	id := key.GetID()
	if id == "" || (key.GetRemoteJID() != "" && key.GetRemoteJID() != jid) || h.chatBlocked(jid) {
		return
	}
	voter := h.resolveSender(ctx, evt.Info.MessageSource)
	if evt.Info.IsFromMe {
		voter = h.resolvePN(ctx, h.ownJID(), types.EmptyJID)
	}
	if voter == "" || evt.Info.ID == "" {
		return
	}
	ts := update.GetSenderTimestampMS()
	if ts <= 0 {
		ts = evt.Info.Timestamp.UnixMilli()
	}
	var choices []byte
	if vote, err := h.wa().DecryptPollVote(ctx, evt); err == nil {
		hashes := make([]string, 0, len(vote.GetSelectedOptions()))
		for _, hash := range vote.GetSelectedOptions() {
			hashes = append(hashes, hex.EncodeToString(hash))
		}
		choices, _ = json.Marshal(hashes)
	}
	if err := h.store.recordPollVote(ctx, jid, id, voter, evt.Info.ID, ts, choices); err != nil {
		h.log.Warnf("store poll vote: %v", err)
	}
}

func (h *Handler) toolPollTally(ctx context.Context, _ *mcp.CallToolRequest, in pollTallyIn) (*mcp.CallToolResult, any, error) {
	if in.ChatJID == "" || in.MessageID == "" || h.chatBlocked(in.ChatJID) {
		return fail("an allowed chat and poll message ID are required")
	}
	var q, data string
	var max int
	err := h.store.db.QueryRowContext(ctx, `SELECT p.question,p.options_json,p.max_choices FROM polls p JOIN messages m ON m.chat_jid=p.chat_jid AND m.id=p.id
		WHERE p.chat_jid=? AND p.id=? AND m.deleted=0`, in.ChatJID, in.MessageID).Scan(&q, &data, &max)
	if errors.Is(err, sql.ErrNoRows) {
		return ok(map[string]any{"coverage": "unavailable_locally"})
	}
	if err != nil {
		return fail("poll lookup failed: %v", err)
	}
	var options []string
	if err := json.Unmarshal([]byte(data), &options); err != nil {
		return fail("poll options are invalid")
	}
	counts := map[string]int{}
	for _, option := range options {
		hash := sha256.Sum256([]byte(option))
		counts[hex.EncodeToString(hash[:])] = 0
	}
	rows, err := h.store.db.QueryContext(ctx, `SELECT choices_json FROM poll_votes WHERE chat_jid=? AND poll_id=?`, in.ChatJID, in.MessageID)
	if err != nil {
		return fail("vote lookup failed: %v", err)
	}
	defer rows.Close()
	unknown := 0
	for rows.Next() {
		var encoded []byte
		if err := rows.Scan(&encoded); err != nil {
			return fail("vote lookup failed: %v", err)
		}
		var hashes []string
		if len(encoded) == 0 || json.Unmarshal(encoded, &hashes) != nil {
			unknown++
			continue
		}
		picked := map[string]bool{}
		valid := true
		for _, hash := range hashes {
			if _, exists := counts[hash]; !exists {
				valid = false
				break
			}
			picked[hash] = true
		}
		if !valid || (max > 0 && len(picked) > max) {
			unknown++
			continue
		}
		for hash := range picked {
			counts[hash]++
		}
	}
	if err := rows.Err(); err != nil {
		return fail("vote lookup failed: %v", err)
	}
	tally := make([]map[string]any, 0, len(options))
	for _, option := range options {
		hash := sha256.Sum256([]byte(option))
		tally = append(tally, map[string]any{"option": option, "votes": counts[hex.EncodeToString(hash[:])]})
	}
	return ok(map[string]any{"coverage": "observed_locally", "question": q, "options": tally, "unknown_votes": unknown})
}
