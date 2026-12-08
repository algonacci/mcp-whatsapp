package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

const groupSchema = `CREATE TABLE IF NOT EXISTS group_cache (chat_jid TEXT PRIMARY KEY, group_json TEXT NOT NULL, fetched_at INTEGER NOT NULL);`

type groupSnapshot struct {
	Name         string
	Topic        string
	TopicID      string
	Announce     bool
	Ephemeral    bool
	Participants []cachedParticipant
}

type cachedParticipant struct {
	JID, Phone, LID   types.JID
	Admin, SuperAdmin bool
}

func parseGroup(raw string) (types.JID, error) {
	raw = strings.TrimSpace(raw)
	if raw != "" && !strings.Contains(raw, "@") {
		raw += "@g.us"
	}
	jid, err := types.ParseJID(raw)
	if err != nil || jid.User == "" || jid.Server != types.GroupServer {
		return types.EmptyJID, fmt.Errorf("an exact group JID is required")
	}
	return jid.ToNonAD(), nil
}

func (s *Store) cachedGroup(ctx context.Context, jid string) (groupSnapshot, int64, error) {
	var group groupSnapshot
	var payload string
	var fetched int64
	err := s.db.QueryRowContext(ctx, `SELECT group_json,fetched_at FROM group_cache WHERE chat_jid=?`, jid).Scan(&payload, &fetched)
	if errors.Is(err, sql.ErrNoRows) {
		return group, 0, nil
	}
	if err != nil {
		return group, 0, err
	}
	if err := json.Unmarshal([]byte(payload), &group); err != nil {
		return group, 0, err
	}
	return group, fetched, nil
}

func (h *Handler) toolGetGroupInfo(ctx context.Context, _ *mcp.CallToolRequest, in groupInfoIn) (*mcp.CallToolResult, any, error) {
	jid, err := parseGroup(in.GroupJID)
	if err != nil || h.chatBlocked(jid.String()) {
		return fail("an allowed group JID is required")
	}
	g, ts, err := h.store.cachedGroup(ctx, jid.String())
	if err != nil {
		return fail("group cache lookup failed: %v", err)
	}
	if ts == 0 {
		return ok(map[string]any{"jid": jid.String(), "cached": false, "status": "refresh_required"})
	}
	participants := make([]map[string]any, 0, len(g.Participants))
	for _, p := range g.Participants {
		participants = append(participants, map[string]any{"jid": p.JID.String(), "name": h.store.GetSenderName(ctx, p.JID.String()), "is_admin": p.Admin, "is_super_admin": p.SuperAdmin})
	}
	return ok(map[string]any{"jid": jid.String(), "cached": true, "cached_at": isoTime(ts), "name": g.Name, "topic": g.Topic,
		"announce": g.Announce, "ephemeral": g.Ephemeral, "participant_count": len(g.Participants), "participants": participants})
}

func (h *Handler) toolRefreshGroup(ctx context.Context, _ *mcp.CallToolRequest, in groupInfoIn) (*mcp.CallToolResult, any, error) {
	jid, err := parseGroup(in.GroupJID)
	if err != nil {
		return fail("%v", err)
	}
	_, err = h.requestAdvanced(ctx, advancedRequest{Action: "refresh_group", Chat: jid})
	if err != nil {
		return fail("%v", err)
	}
	return h.toolGetGroupInfo(ctx, nil, in)
}

func (h *Handler) refreshGroup(ctx context.Context, jid types.JID) (map[string]any, error) {
	if jid.Server != types.GroupServer {
		return nil, fmt.Errorf("group JID required")
	}
	if err := h.store.claimAdvanced(ctx, "group_refresh", 1, time.Now()); err != nil {
		return nil, err
	}
	info, err := h.net().GetGroupInfo(ctx, jid)
	if err != nil {
		return nil, fmt.Errorf("group metadata could not be refreshed: %w", err)
	}
	if info == nil || info.JID.ToNonAD() != jid {
		return nil, fmt.Errorf("group metadata response did not match the requested group")
	}
	g := groupSnapshot{Name: info.Name, Topic: info.Topic, TopicID: info.TopicID, Announce: info.IsAnnounce, Ephemeral: info.IsEphemeral, Participants: make([]cachedParticipant, 0, len(info.Participants))}
	for _, p := range info.Participants {
		g.Participants = append(g.Participants, cachedParticipant{JID: p.JID.ToNonAD(), Phone: p.PhoneNumber.ToNonAD(), LID: p.LID.ToNonAD(), Admin: p.IsAdmin, SuperAdmin: p.IsSuperAdmin})
	}
	payload, err := json.Marshal(g)
	if err != nil {
		return nil, err
	}
	tx, err := h.store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO group_cache VALUES(?,?,?) ON CONFLICT(chat_jid) DO UPDATE SET group_json=excluded.group_json,fetched_at=excluded.fetched_at`, jid.String(), string(payload), time.Now().Unix()); err != nil {
		return nil, err
	}
	if g.Name != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE chats SET name=? WHERE jid=?`, g.Name, jid.String()); err != nil {
			return nil, err
		}
	}
	return map[string]any{"status": "refreshed"}, tx.Commit()
}

type groupAdminIn struct {
	GroupJID     string   `json:"group_jid"`
	Action       string   `json:"action" jsonschema:"rename, topic, add, remove, or leave"`
	Text         string   `json:"text,omitempty" jsonschema:"new name or topic"`
	Participants []string `json:"participants,omitempty" jsonschema:"1–5 exact participant JIDs for add or remove"`
}

func validateGroupOp(req advancedRequest) error {
	if req.Chat.Server != types.GroupServer || req.Chat.User == "" {
		return fmt.Errorf("group JID required")
	}
	switch req.Action {
	case "rename", "topic":
		limit := 1024
		if req.Action == "rename" {
			limit = 100
		}
		if len(req.Participants) != 0 || (req.Action == "rename" && strings.TrimSpace(req.Text) == "") || utf8.RuneCountInString(req.Text) > limit || strings.ContainsFunc(req.Text, unicode.IsControl) {
			return fmt.Errorf("invalid group name or topic")
		}
	case "add", "remove":
		if req.Text != "" || len(req.Participants) < 1 || len(req.Participants) > 5 {
			return fmt.Errorf("provide 1–5 exact participant JIDs")
		}
		seen := map[types.JID]bool{}
		for _, p := range req.Participants {
			if p.User == "" || p != p.ToNonAD() || (p.Server != types.DefaultUserServer && p.Server != types.HiddenUserServer) || seen[p] {
				return fmt.Errorf("invalid or duplicate participant JID")
			}
			seen[p] = true
		}
	case "leave":
		if req.Text != "" || len(req.Participants) != 0 {
			return fmt.Errorf("leave takes only the group JID")
		}
	default:
		return fmt.Errorf("unknown group action")
	}
	return nil
}

func (h *Handler) toolGroupAdmin(ctx context.Context, call *mcp.CallToolRequest, in groupAdminIn) (*mcp.CallToolResult, any, error) {
	group, err := parseGroup(in.GroupJID)
	if err != nil {
		return fail("%v", err)
	}
	if err := h.cfg.authorizeAdvanced(group); err != nil {
		return fail("%v", err)
	}
	req := advancedRequest{Chat: group, Action: in.Action, Text: in.Text}
	for _, raw := range in.Participants {
		jid, err := types.ParseJID(raw)
		if err != nil {
			return fail("invalid participant JID")
		}
		req.Participants = append(req.Participants, jid)
	}
	if err := validateGroupOp(req); err != nil {
		return fail("%v", err)
	}
	detail := fmt.Sprintf("New value: %q\nParticipants: %v", req.Text, req.Participants)
	req, prompt, err := h.confirmAction(ctx, call, req, detail)
	if err != nil {
		return fail("%v", err)
	}
	if prompt != nil {
		return prompt, nil, nil
	}
	result, err := h.requestAdvanced(ctx, req)
	if err != nil {
		return fail("%v", err)
	}
	return ok(result)
}

type groupAdminNetwork interface {
	SetGroupName(context.Context, types.JID, string) error
	SetGroupTopic(context.Context, types.JID, string, string, string) error
	UpdateGroupParticipants(context.Context, types.JID, []types.JID, whatsmeow.ParticipantChange) ([]types.GroupParticipant, error)
	LeaveGroup(context.Context, types.JID) error
}

func (h *Handler) executeGroupAdmin(ctx context.Context, req advancedRequest) (map[string]any, error) {
	if err := validateGroupOp(req); err != nil {
		return nil, err
	}
	if err := h.consumeApproval(ctx, req); err != nil {
		return nil, err
	}
	g, ts, err := h.store.cachedGroup(ctx, req.Chat.String())
	if err != nil {
		return nil, err
	}
	if ts == 0 || time.Since(time.Unix(ts, 0)) > 5*time.Minute {
		return nil, fmt.Errorf("refresh group information before making changes")
	}
	own := h.ownJID()
	member, admin := false, false
	for _, p := range g.Participants {
		if p.JID == own || p.Phone == own || p.LID == own || h.resolvePN(ctx, p.JID, p.Phone) == h.resolvePN(ctx, own, types.EmptyJID) {
			member = true
			admin = p.Admin || p.SuperAdmin
			break
		}
	}
	if !member || (req.Action != "leave" && !admin) {
		return nil, fmt.Errorf("the linked account does not have the required group role")
	}
	net, ok := h.net().(groupAdminNetwork)
	if !ok {
		return nil, fmt.Errorf("leader cannot perform group administration")
	}
	if err := h.store.claimAdvanced(ctx, "admin", 1, time.Now()); err != nil {
		return nil, err
	}
	if _, err := h.store.db.ExecContext(ctx, `DELETE FROM group_cache WHERE chat_jid=?`, req.Chat.String()); err != nil {
		return nil, err
	}
	result := map[string]any{"status": "confirmed", "chat_jid": req.Chat.String()}
	switch req.Action {
	case "rename":
		err = net.SetGroupName(ctx, req.Chat, req.Text)
	case "topic":
		err = net.SetGroupTopic(ctx, req.Chat, g.TopicID, "", req.Text)
	case "leave":
		err = net.LeaveGroup(ctx, req.Chat)
	case "add", "remove":
		var participants []types.GroupParticipant
		participants, err = net.UpdateGroupParticipants(ctx, req.Chat, req.Participants, whatsmeow.ParticipantChange(req.Action))
		byTarget := map[types.JID]int{}
		for _, participant := range participants {
			for _, jid := range []types.JID{participant.JID, participant.PhoneNumber, participant.LID} {
				if !jid.IsEmpty() {
					byTarget[jid.ToNonAD()] = participant.Error
				}
			}
		}
		status := make([]map[string]any, 0, len(req.Participants))
		for _, target := range req.Participants {
			code, found := byTarget[target]
			row := map[string]any{"jid": target.String(), "status": "unknown"}
			if found && code == 0 {
				row["status"] = "confirmed"
			} else if found {
				row["status"] = "rejected"
				row["provider_code"] = code
			}
			if !found || code != 0 {
				result["status"] = "partial"
			}
			status = append(status, row)
		}
		result["participants"] = status
	}
	if err != nil {
		result["status"] = "uncertain"
	} // Some writes may have reached WhatsApp before the response was lost.
	h.log.Infof("[audit] group %s for %s: %s", req.Action, req.Chat, result["status"])
	return result, nil
}
