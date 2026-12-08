package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow/types"
)

// RegisterTools registers all WhatsApp MCP tools.
func (h *Handler) RegisterTools(server *mcp.Server) {
	if h.cfg.Advanced && !h.cfg.ReadOnly {
		mcp.AddTool(server, &mcp.Tool{Name: "send_poll", Description: "Send one poll to a chat explicitly permitted by both allowlists."}, h.toolSendPoll)
		mcp.AddTool(server, &mcp.Tool{Name: "backfill_history", Description: "Request a bounded batch of older messages from WhatsApp for one explicitly allowed chat."}, h.toolBackfill)
	}
	mcp.AddTool(server, &mcp.Tool{Name: "get_poll_tally", Description: "Read locally observed aggregate votes for a stored poll."}, h.toolPollTally)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "search_contacts",
		Description: "Search WhatsApp contacts by name or phone number.",
	}, h.toolSearchContacts)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_messages",
		Description: "Get WhatsApp messages matching criteria (chat, sender, date range, content search) with optional surrounding context.",
	}, h.toolListMessages)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_chats",
		Description: "List WhatsApp chats with metadata, optionally including each chat's last message.",
	}, h.toolListChats)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "export_history",
		Description: "Export stored messages from one or all visible WhatsApp chats into a private local JSON file.",
	}, h.toolExportHistory)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_chat",
		Description: "Get WhatsApp chat metadata by JID.",
	}, h.toolGetChat)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_direct_chat_by_contact",
		Description: "Find the direct (non-group) chat with a contact by phone number.",
	}, h.toolGetDirectChat)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_contact_chats",
		Description: "List all WhatsApp chats involving a contact (their direct chat and groups they have sent messages in).",
	}, h.toolGetContactChats)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_last_interaction",
		Description: "Get the most recent WhatsApp message involving a contact.",
	}, h.toolGetLastInteraction)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_message_context",
		Description: "Get messages immediately before and after a specific message.",
	}, h.toolGetMessageContext)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_group_info",
		Description: "Get group metadata: name, topic, admins and participants.",
	}, h.toolGetGroupInfo)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "mark_read",
		Description: "Send read receipts for messages in a chat (the normal app behavior).",
	}, h.toolMarkRead)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "send_message",
		Description: "Send a WhatsApp text message to a person or group. Recipient is a phone number (country code, no +) or a JID.",
	}, h.toolSendMessage)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "send_file",
		Description: "Send a file via WhatsApp with an optional caption and quoted reply.",
	}, h.toolSendFile)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "send_audio_message",
		Description: "Send audio as a playable WhatsApp voice note with an optional quoted reply.",
	}, h.toolSendAudioMessage)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "react_message",
		Description: "React to a WhatsApp message with an emoji (sends the same way a phone does).",
	}, h.toolReactMessage)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "download_media",
		Description: "Download the media of a WhatsApp message and return the local file path.",
	}, h.toolDownloadMedia)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "edit_message",
		Description: "Edit a previously sent WhatsApp text message.",
	}, h.toolEditMessage)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "delete_message",
		Description: "Delete (revoke) a WhatsApp message: own messages always; others' messages when admin.",
	}, h.toolDeleteMessage)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "screenshot",
		Description: "Render a WhatsApp-style PNG snapshot from the local database: the chat list, or the message thread of one chat (like open-wa screenshots, but headless).",
	}, h.toolScreenshot)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "transcribe_audio",
		Description: "Download a voice note and transcribe it through the configured OpenAI-compatible transcription API.",
	}, h.toolTranscribeAudio)
}

// --- input types (schemas inferred; jsonschema tag = description) ---

type searchContactsIn struct {
	Query string `json:"query" jsonschema:"search term matched against contact names or phone numbers"`
}

type listMessagesIn struct {
	After          string `json:"after,omitempty" jsonschema:"ISO-8601 timestamp: only messages after this"`
	Before         string `json:"before,omitempty" jsonschema:"ISO-8601 timestamp: only messages before this"`
	Sender         string `json:"sender,omitempty" jsonschema:"filter by sender phone number or JID"`
	ChatJID        string `json:"chat_jid,omitempty" jsonschema:"filter by chat JID"`
	Query          string `json:"query,omitempty" jsonschema:"full-text search over message content"`
	Limit          int    `json:"limit,omitempty" jsonschema:"maximum messages to return (default 20, max 200)"`
	Page           int    `json:"page,omitempty" jsonschema:"page number for pagination (default 0)"`
	IncludeContext *bool  `json:"include_context,omitempty" jsonschema:"include surrounding messages for each match (default true)"`
	ContextBefore  int    `json:"context_before,omitempty" jsonschema:"messages before each match (default 1)"`
	ContextAfter   int    `json:"context_after,omitempty" jsonschema:"messages after each match (default 1)"`
}

type listChatsIn struct {
	Query              string `json:"query,omitempty" jsonschema:"filter chats by name or JID"`
	Limit              int    `json:"limit,omitempty" jsonschema:"maximum chats to return (default 20)"`
	Page               int    `json:"page,omitempty" jsonschema:"page number for pagination (default 0)"`
	IncludeLastMessage *bool  `json:"include_last_message,omitempty" jsonschema:"include each chat's last message (default true)"`
	SortBy             string `json:"sort_by,omitempty" jsonschema:"sort by 'last_active' (default) or 'name'"`
}

type getChatIn struct {
	ChatJID            string `json:"chat_jid" jsonschema:"the chat JID"`
	IncludeLastMessage *bool  `json:"include_last_message,omitempty" jsonschema:"include the last message (default true)"`
}

type phoneIn struct {
	SenderPhoneNumber string `json:"sender_phone_number" jsonschema:"the contact's phone number (country code, no +)"`
}

type contactChatsIn struct {
	JID   string `json:"jid" jsonschema:"the contact's JID or phone number"`
	Limit int    `json:"limit,omitempty" jsonschema:"maximum chats to return (default 20)"`
	Page  int    `json:"page,omitempty" jsonschema:"page number (default 0)"`
}

type lastInteractionIn struct {
	JID string `json:"jid" jsonschema:"the contact's JID or phone number"`
}

type messageContextIn struct {
	MessageID string `json:"message_id" jsonschema:"the message ID"`
	ChatJID   string `json:"chat_jid" jsonschema:"the chat JID containing the message"`
	Before    int    `json:"before,omitempty" jsonschema:"messages before the target (default 5)"`
	After     int    `json:"after,omitempty" jsonschema:"messages after the target (default 5)"`
}

type sendMessageIn struct {
	Recipient string   `json:"recipient" jsonschema:"phone number (country code, no +) or JID"`
	Message   string   `json:"message" jsonschema:"the text to send"`
	ReplyTo   string   `json:"reply_to,omitempty" jsonschema:"message ID to quote/reply to (must exist locally)"`
	Mentions  []string `json:"mentions,omitempty" jsonschema:"JIDs or phone numbers to mention (@mention in the text yourself)"`
}

type reactMessageIn struct {
	ChatJID   string `json:"chat_jid" jsonschema:"the chat JID containing the message"`
	MessageID string `json:"message_id" jsonschema:"the ID of the message to react to"`
	Emoji     string `json:"emoji" jsonschema:"a single emoji (send empty string to remove a reaction)"`
}

type groupInfoIn struct {
	GroupJID string `json:"group_jid" jsonschema:"the group JID (…@g.us) or bare group id"`
}

type markReadIn struct {
	ChatJID    string   `json:"chat_jid" jsonschema:"the chat JID"`
	MessageIDs []string `json:"message_ids" jsonschema:"incoming message IDs to mark read (max 50)"`
}

type screenshotIn struct {
	ChatJID string `json:"chat_jid,omitempty" jsonschema:"omit for the chat list; set to render that chat's message thread"`
	Limit   int    `json:"limit,omitempty" jsonschema:"rows/messages to render (default 12, max 30)"`
}

type sendFileIn struct {
	Recipient string `json:"recipient" jsonschema:"phone number (country code, no +) or JID"`
	MediaPath string `json:"media_path" jsonschema:"absolute path of the file to send"`
	Caption   string `json:"caption,omitempty" jsonschema:"optional caption"`
	ReplyTo   string `json:"reply_to,omitempty" jsonschema:"ID of a message to quote in the recipient chat"`
}

type sendAudioIn struct {
	Recipient string `json:"recipient" jsonschema:"phone number (country code, no +) or JID"`
	MediaPath string `json:"media_path" jsonschema:"absolute path of the audio file"`
	ReplyTo   string `json:"reply_to,omitempty" jsonschema:"ID of a message to quote in the recipient chat"`
}

type downloadMediaIn struct {
	MessageID string `json:"message_id" jsonschema:"the ID of the media message"`
	ChatJID   string `json:"chat_jid" jsonschema:"the chat JID containing the message"`
}

type editMessageIn struct {
	MessageID string `json:"message_id" jsonschema:"the ID of your message to edit"`
	ChatJID   string `json:"chat_jid" jsonschema:"the chat JID"`
	NewText   string `json:"new_text" jsonschema:"the replacement text"`
}

type deleteMessageIn struct {
	MessageID string `json:"message_id" jsonschema:"the ID of the message to delete"`
	ChatJID   string `json:"chat_jid" jsonschema:"the chat JID"`
	ForMe     *bool  `json:"for_me,omitempty" jsonschema:"true = delete only for me (default), false = delete for everyone (admin required for others' messages)"`
}

type transcribeIn struct {
	MessageID string `json:"message_id" jsonschema:"the ID of the voice-note message"`
	ChatJID   string `json:"chat_jid" jsonschema:"the chat JID containing the message"`
}

// --- result helpers ---

func toolResult(v any) (*mcp.CallToolResult, any, error) {
	b, err := encodeToolOutput(v)
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil, nil
}

func fail(format string, args ...any) (*mcp.CallToolResult, any, error) {
	return toolResult(map[string]any{"success": false, "error": fmt.Sprintf(format, args...)})
}

func ok(v map[string]any) (*mcp.CallToolResult, any, error) {
	if v == nil {
		v = map[string]any{"success": true}
	} else {
		v["success"] = true
	}
	return toolResult(v)
}

// guarded returns an error string when sending is not allowed.
func (h *Handler) guarded(recipientUser string) string {
	if h.cfg.ReadOnly {
		return "server is in read-only mode (MCP_WHATSAPP_READONLY=1)"
	}
	if !h.net().IsConnected() {
		return "not connected to WhatsApp (still starting, or not paired: run `mcp-whatsapp pair`)"
	}
	if !h.cfg.allowed(recipientUser) {
		return "recipient not allowed by MCP_WHATSAPP_ALLOWLIST"
	}
	if !h.claimSendSlot() {
		limit := h.cfg.MaxSendsPerMinute
		if limit == 0 {
			limit = 20
		}
		return fmt.Sprintf("send rate limit exceeded (MCP_WHATSAPP_MAX_SENDS_PER_MINUTE=%d); anti-ban guardrail", limit)
	}
	return ""
}

// chatBlocked reports whether a chat is hidden by the read-side allowlist.
func (h *Handler) chatBlocked(chatJID string) bool {
	return !h.cfg.chatAllowed(chatJID)
}

// msgToMap renders a message row for tool output.
func msgToMap(m *MsgRow) map[string]any {
	out := map[string]any{
		"id":           m.ID,
		"chat_jid":     m.ChatJID,
		"timestamp":    isoTime(m.Timestamp),
		"sender":       m.Sender,
		"sender_name":  m.SenderName,
		"is_from_me":   m.IsFromMe,
		"message_type": m.MessageType,
		"content":      m.Content,
	}
	if m.Caption != "" {
		out["caption"] = m.Caption
	}
	if m.MediaType != "" {
		out["media_type"] = m.MediaType
		out["filename"] = m.Filename
	}
	if m.QuotedID != "" {
		out["quoted_id"] = m.QuotedID
	}
	if m.QuotedText != "" {
		out["quoted_text"] = m.QuotedText
	}
	if m.Edited {
		out["edited"] = true
	}
	if m.Forwarded {
		out["forwarded"] = true
	}
	if m.Deleted {
		out["deleted"] = true
		out["content"] = ""
	} else if m.Transcript != "" {
		out["transcript"] = m.Transcript
	}
	return out
}

// --- read tools ---

func (h *Handler) toolSearchContacts(ctx context.Context, req *mcp.CallToolRequest, in searchContactsIn) (*mcp.CallToolResult, any, error) {
	if in.Query == "" {
		return fail("query is required")
	}
	contacts, err := h.store.SearchContacts(ctx, in.Query, h.cfg.ChatAllowlist)
	if err != nil {
		return fail("database error: %v", err)
	}
	if contacts == nil {
		contacts = []map[string]any{}
	}
	return ok(map[string]any{"contacts": contacts})
}

func (h *Handler) toolListMessages(ctx context.Context, req *mcp.CallToolRequest, in listMessagesIn) (*mcp.CallToolResult, any, error) {
	if in.ChatJID != "" && h.chatBlocked(in.ChatJID) {
		return fail("chat not allowed by MCP_WHATSAPP_CHAT_ALLOWLIST")
	}
	rows, err := h.store.ListMessages(ctx, in.After, in.Before, in.Sender, in.ChatJID, in.Query, in.Limit, in.Page)
	if err != nil {
		return fail("%v", err)
	}
	filtered := rows[:0]
	for _, m := range rows {
		if !h.chatBlocked(m.ChatJID) {
			filtered = append(filtered, m)
		}
	}
	rows = filtered

	includeContext := in.IncludeContext == nil || *in.IncludeContext
	if !includeContext || len(rows) == 0 {
		out := []map[string]any{}
		for _, m := range rows {
			out = append(out, msgToMap(m))
		}
		return ok(map[string]any{"messages": out})
	}

	cb := clampInt(in.ContextBefore, 1, 10)
	ca := clampInt(in.ContextAfter, 1, 10)
	seen := map[string]bool{}
	out := []map[string]any{}
	add := func(m *MsgRow) {
		key := m.ChatJID + "|" + m.ID
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, msgToMap(m))
	}
	for _, m := range rows {
		before, err := h.store.GetMessagesAround(ctx, m.ChatJID, m.Timestamp, true, cb)
		if err == nil {
			for _, b := range before {
				add(b)
			}
		}
		add(m)
		after, err := h.store.GetMessagesAround(ctx, m.ChatJID, m.Timestamp, false, ca)
		if err == nil {
			for _, a := range after {
				add(a)
			}
		}
	}
	return ok(map[string]any{"messages": out})
}

func (h *Handler) toolListChats(ctx context.Context, req *mcp.CallToolRequest, in listChatsIn) (*mcp.CallToolResult, any, error) {
	includeLast := in.IncludeLastMessage == nil || *in.IncludeLastMessage
	chats, err := h.store.ListChats(ctx, in.Query, in.Limit, in.Page, includeLast, in.SortBy)
	if err != nil {
		return fail("database error: %v", err)
	}
	filtered := chats[:0]
	for _, c := range chats {
		if jid, ok := c["jid"].(string); ok && !h.chatBlocked(jid) {
			filtered = append(filtered, c)
		}
	}
	chats = filtered
	if chats == nil {
		chats = []map[string]any{}
	}
	return ok(map[string]any{"chats": chats})
}

func (h *Handler) toolGetChat(ctx context.Context, req *mcp.CallToolRequest, in getChatIn) (*mcp.CallToolResult, any, error) {
	if h.chatBlocked(in.ChatJID) {
		return fail("chat not allowed by MCP_WHATSAPP_CHAT_ALLOWLIST")
	}
	chat, err := h.store.GetChat(ctx, in.ChatJID, in.IncludeLastMessage == nil || *in.IncludeLastMessage)
	if err != nil {
		return fail("database error: %v", err)
	}
	if chat == nil {
		return fail("chat %s not found", in.ChatJID)
	}
	return ok(chat)
}

func (h *Handler) toolGetDirectChat(ctx context.Context, req *mcp.CallToolRequest, in phoneIn) (*mcp.CallToolResult, any, error) {
	if in.SenderPhoneNumber == "" {
		return fail("sender_phone_number is required")
	}
	chats, err := h.store.SearchContacts(ctx, in.SenderPhoneNumber, h.cfg.ChatAllowlist)
	if err != nil {
		return fail("database error: %v", err)
	}
	// Try each matching contact JID for a direct chat.
	for _, c := range chats {
		chat, err := h.store.GetChat(ctx, c["jid"].(string), true)
		if err == nil && chat != nil {
			return ok(chat)
		}
	}
	chatJID := in.SenderPhoneNumber + "@s.whatsapp.net"
	if h.chatBlocked(chatJID) {
		return fail("chat not allowed by MCP_WHATSAPP_CHAT_ALLOWLIST")
	}
	chat, err := h.store.GetChat(ctx, chatJID, true)
	if err != nil {
		return fail("database error: %v", err)
	}
	if chat == nil {
		return fail("no direct chat found for %s", in.SenderPhoneNumber)
	}
	return ok(chat)
}

func (h *Handler) toolGetContactChats(ctx context.Context, req *mcp.CallToolRequest, in contactChatsIn) (*mcp.CallToolResult, any, error) {
	if in.JID == "" {
		return fail("jid is required")
	}
	chats, err := h.store.GetContactChats(ctx, in.JID, in.Limit, in.Page)
	if err != nil {
		return fail("database error: %v", err)
	}
	if chats == nil {
		chats = []map[string]any{}
	}
	return ok(map[string]any{"chats": chats})
}

func (h *Handler) toolGetLastInteraction(ctx context.Context, req *mcp.CallToolRequest, in lastInteractionIn) (*mcp.CallToolResult, any, error) {
	if in.JID == "" {
		return fail("jid is required")
	}
	chatGuess := in.JID
	if !strings.Contains(in.JID, "@") {
		chatGuess = in.JID + "@s.whatsapp.net"
	}
	if h.chatBlocked(chatGuess) {
		return fail("chat not allowed by MCP_WHATSAPP_CHAT_ALLOWLIST")
	}
	msg, err := h.store.GetLastInteraction(ctx, in.JID)
	if err != nil {
		return fail("database error: %v", err)
	}
	if msg == nil {
		return fail("no interaction found with %s", in.JID)
	}
	return ok(msgToMap(msg))
}

// toolGetGroupInfo returns group metadata; a plain server query with no
// side effects.
func (h *Handler) toolGetGroupInfo(ctx context.Context, req *mcp.CallToolRequest, in groupInfoIn) (*mcp.CallToolResult, any, error) {
	if in.GroupJID == "" {
		return fail("group_jid is required")
	}
	jidStr := in.GroupJID
	if !strings.Contains(jidStr, "@") {
		jidStr += "@g.us"
	}
	j, err := types.ParseJID(jidStr)
	if err != nil {
		return fail("invalid group JID: %v", err)
	}
	if h.chatBlocked(j.String()) {
		return fail("chat not allowed by MCP_WHATSAPP_CHAT_ALLOWLIST")
	}
	if !h.net().IsConnected() {
		return fail("not connected to WhatsApp (still starting, or not paired: run `mcp-whatsapp pair`)")
	}
	info, err := h.net().GetGroupInfo(ctx, j)
	if err != nil {
		return fail("failed to get group info: %v", err)
	}
	participants := make([]map[string]any, 0, len(info.Participants))
	for _, p := range info.Participants {
		pjid := p.JID.ToNonAD().String()
		participants = append(participants, map[string]any{
			"jid":            pjid,
			"name":           h.senderName(ctx, pjid, ""),
			"is_admin":       p.IsAdmin,
			"is_super_admin": p.IsSuperAdmin,
		})
	}
	return ok(map[string]any{
		"jid":               info.JID.String(),
		"name":              info.Name,
		"topic":             info.Topic,
		"announce":          info.IsAnnounce,
		"ephemeral":         info.IsEphemeral,
		"participant_count": len(info.Participants),
		"participants":      participants,
	})
}

// toolMarkRead sends normal read receipts; native app behavior, no ban risk.
func (h *Handler) toolMarkRead(ctx context.Context, req *mcp.CallToolRequest, in markReadIn) (*mcp.CallToolResult, any, error) {
	if in.ChatJID == "" || len(in.MessageIDs) == 0 {
		return fail("chat_jid and message_ids are required")
	}
	if h.chatBlocked(in.ChatJID) {
		return fail("chat not allowed by MCP_WHATSAPP_CHAT_ALLOWLIST")
	}
	if !h.net().IsConnected() {
		return fail("not connected to WhatsApp (still starting, or not paired: run `mcp-whatsapp pair`)")
	}
	if len(in.MessageIDs) > 50 {
		in.MessageIDs = in.MessageIDs[:50]
	}
	chat, err := types.ParseJID(in.ChatJID)
	if err != nil {
		return fail("invalid chat JID: %v", err)
	}
	bySender := map[string][]types.MessageID{}
	marked, missing := 0, []string{}
	for _, id := range in.MessageIDs {
		msg, err := h.store.GetMessage(ctx, in.ChatJID, id)
		if err != nil {
			return fail("database error: %v", err)
		}
		if msg == nil || msg.IsFromMe || msg.Deleted {
			missing = append(missing, id)
			continue
		}
		bySender[msg.Sender] = append(bySender[msg.Sender], id)
	}
	receipts := map[string]int{}
	for senderStr, ids := range bySender {
		sender, err := types.ParseJID(senderStr)
		if err != nil {
			continue
		}
		if err := h.net().MarkRead(ctx, ids, time.Now(), chat, sender); err != nil {
			return fail("failed to send receipt: %v", err)
		}
		if err := h.store.recordReadIDs(ctx, in.ChatJID, ids); err != nil {
			return fail("receipt sent but local read state could not be saved: %v", err)
		}
		marked += len(ids)
		receipts[senderStr] = len(ids)
	}
	return ok(map[string]any{"message": fmt.Sprintf("marked %d message(s) read", marked), "receipts": receipts, "skipped": missing})
}

// toolReactMessage sends a reaction the same way a phone does.
func (h *Handler) toolReactMessage(ctx context.Context, req *mcp.CallToolRequest, in reactMessageIn) (*mcp.CallToolResult, any, error) {
	if in.ChatJID == "" || in.MessageID == "" {
		return fail("chat_jid and message_id are required")
	}
	if emoji := []rune(in.Emoji); len(emoji) > 12 {
		return fail("emoji must be a short reaction (or empty to remove)")
	}
	if h.chatBlocked(in.ChatJID) {
		return fail("chat not allowed by MCP_WHATSAPP_CHAT_ALLOWLIST")
	}
	j, err := types.ParseJID(in.ChatJID)
	if err != nil {
		return fail("invalid chat JID: %v", err)
	}
	if guard := h.guarded(j.User); guard != "" {
		return fail("%s", guard)
	}
	msg, err := h.store.GetMessageFlexible(ctx, in.ChatJID, j.User, in.MessageID)
	if err != nil {
		return fail("database error: %v", err)
	}
	if msg == nil {
		return fail("message %s not found locally (list the chat first)", in.MessageID)
	}
	sender, err := types.ParseJID(msg.Sender)
	if err != nil {
		return fail("cannot resolve message author: %v", err)
	}
	resp, err := h.net().SendMessage(ctx, j, h.wa().BuildReaction(j, sender, in.MessageID, in.Emoji))
	if err != nil {
		return fail("failed to send reaction: %v", err)
	}
	action := "reacted"
	if in.Emoji == "" {
		action = "removed reaction on"
	}
	row, err := h.storeOutgoing(resp, "Reacted with "+in.Emoji, "reaction", "", "", in.MessageID)
	if err != nil {
		return fail("%v", err)
	}
	return ok(map[string]any{"message": action, "message_id": row.ID, "chat_jid": row.ChatJID})
}

// toolScreenshot renders a WhatsApp-style PNG of the chat list or one chat's
// thread, entirely from the local database (works without a connection).
func (h *Handler) toolScreenshot(ctx context.Context, req *mcp.CallToolRequest, in screenshotIn) (*mcp.CallToolResult, any, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = 12
	}
	if limit > 30 {
		limit = 30
	}
	own := ""
	connected := h.net().IsConnected()
	if h.wa() != nil {
		own = h.ownJID().User
	}

	if in.ChatJID == "" {
		path, err := renderChatList(h.cfg, h.store, connected, own, limit)
		if err != nil {
			return fail("failed to render snapshot: %v", err)
		}
		return ok(map[string]any{"message": "chat-list snapshot rendered; open or read the file to view it", "file_path": path, "kind": "chatlist"})
	}
	if h.chatBlocked(in.ChatJID) {
		return fail("chat not allowed by MCP_WHATSAPP_CHAT_ALLOWLIST")
	}
	// Only render chats we actually know.
	chat, err := h.store.GetChat(ctx, in.ChatJID, false)
	if err != nil {
		return fail("database error: %v", err)
	}
	if chat == nil {
		return fail("chat %s not found locally", in.ChatJID)
	}
	path, err := renderThread(h.cfg, h.store, in.ChatJID, limit)
	if err != nil {
		return fail("failed to render snapshot: %v", err)
	}
	return ok(map[string]any{"message": "thread snapshot rendered; open or read the file to view it", "file_path": path, "kind": "thread", "chat_jid": in.ChatJID})
}

// toolGetMessageContext returns messages immediately around a specific message.
func (h *Handler) toolGetMessageContext(ctx context.Context, req *mcp.CallToolRequest, in messageContextIn) (*mcp.CallToolResult, any, error) {
	if in.MessageID == "" || in.ChatJID == "" {
		return fail("message_id and chat_jid are required")
	}
	if h.chatBlocked(in.ChatJID) {
		return fail("chat not allowed by MCP_WHATSAPP_CHAT_ALLOWLIST")
	}
	target, err := h.store.getMessage(ctx, in.ChatJID, in.MessageID, msgColsWithTranscript)
	if err != nil {
		return fail("database error: %v", err)
	}
	if target == nil {
		return fail("message %s not found in %s", in.MessageID, in.ChatJID)
	}
	before, err := h.store.GetMessagesAround(ctx, in.ChatJID, target.Timestamp, true, clampInt(in.Before, 5, 20))
	if err != nil {
		return fail("database error: %v", err)
	}
	after, err := h.store.GetMessagesAround(ctx, in.ChatJID, target.Timestamp, false, clampInt(in.After, 5, 20))
	if err != nil {
		return fail("database error: %v", err)
	}
	ctxOut := []map[string]any{}
	for _, m := range before {
		ctxOut = append(ctxOut, msgToMap(m))
	}
	ctxOut = append(ctxOut, msgToMap(target))
	for _, m := range after {
		ctxOut = append(ctxOut, msgToMap(m))
	}
	return ok(map[string]any{"messages": ctxOut})
}

// --- write tools ---

func (h *Handler) toolSendMessage(ctx context.Context, req *mcp.CallToolRequest, in sendMessageIn) (*mcp.CallToolResult, any, error) {
	if in.Recipient == "" {
		return fail("recipient is required")
	}
	j, err := parseRecipient(in.Recipient)
	if err != nil {
		return fail("%v", err)
	}
	if guard := h.guarded(j.User); guard != "" {
		return fail("%s", guard)
	}
	var reply *MsgRow
	if in.ReplyTo != "" {
		reply, err = h.store.GetMessageFlexible(ctx, j.String(), j.User, in.ReplyTo)
		if err != nil {
			return fail("database error: %v", err)
		}
		if reply == nil {
			return fail("reply target %s not found locally (list the chat first)", in.ReplyTo)
		}
	}
	row, err := h.sendText(ctx, j, in.Message, reply, in.Mentions)
	if err != nil {
		return fail("failed to send message: %v", err)
	}
	return ok(map[string]any{"message": "sent", "message_id": row.ID, "chat_jid": row.ChatJID})
}

func (h *Handler) mediaReplyTarget(ctx context.Context, to types.JID, id string) (*MsgRow, error) {
	if id == "" {
		return nil, nil
	}
	to = to.ToNonAD()
	if h.chatBlocked(to.String()) {
		return nil, fmt.Errorf("reply target is outside MCP_WHATSAPP_CHAT_ALLOWLIST")
	}
	reply, err := h.store.GetMessage(ctx, to.String(), id)
	if err != nil {
		return nil, err
	}
	if client := h.wa(); reply == nil && client != nil && client.Store != nil && client.Store.LIDs != nil {
		alternate, err := client.Store.GetAltJID(ctx, to)
		if err != nil {
			return nil, err
		}
		if !alternate.IsEmpty() {
			reply, err = h.store.GetMessage(ctx, alternate.ToNonAD().String(), id)
			if err != nil {
				return nil, err
			}
		}
	}
	if reply == nil || reply.Deleted {
		return nil, fmt.Errorf("reply target %s is unavailable in this chat", id)
	}
	return reply, nil
}

func (h *Handler) toolSendFile(ctx context.Context, req *mcp.CallToolRequest, in sendFileIn) (*mcp.CallToolResult, any, error) {
	if in.Recipient == "" || in.MediaPath == "" {
		return fail("recipient and media_path are required")
	}
	j, err := parseRecipient(in.Recipient)
	if err != nil {
		return fail("%v", err)
	}
	if guard := h.guarded(j.User); guard != "" {
		return fail("%s", guard)
	}
	reply, err := h.mediaReplyTarget(ctx, j, in.ReplyTo)
	if err != nil {
		return fail("%v", err)
	}
	row, err := h.sendFile(ctx, j, in.MediaPath, in.Caption, reply)
	if err != nil {
		return fail("failed to send file: %v", err)
	}
	return ok(map[string]any{"message": "file sent", "message_id": row.ID, "chat_jid": row.ChatJID, "filename": row.Filename})
}

func (h *Handler) toolSendAudioMessage(ctx context.Context, req *mcp.CallToolRequest, in sendAudioIn) (*mcp.CallToolResult, any, error) {
	if in.Recipient == "" || in.MediaPath == "" {
		return fail("recipient and media_path are required")
	}
	j, err := parseRecipient(in.Recipient)
	if err != nil {
		return fail("%v", err)
	}
	if guard := h.guarded(j.User); guard != "" {
		return fail("%s", guard)
	}
	reply, err := h.mediaReplyTarget(ctx, j, in.ReplyTo)
	if err != nil {
		return fail("%v", err)
	}
	row, err := h.sendVoiceNote(ctx, j, in.MediaPath, reply)
	if err != nil {
		return fail("failed to send audio message: %v", err)
	}
	return ok(map[string]any{"message": "voice note sent", "message_id": row.ID, "chat_jid": row.ChatJID})
}

func (h *Handler) toolDownloadMedia(ctx context.Context, req *mcp.CallToolRequest, in downloadMediaIn) (*mcp.CallToolResult, any, error) {
	if in.MessageID == "" || in.ChatJID == "" {
		return fail("message_id and chat_jid are required")
	}
	if h.chatBlocked(in.ChatJID) {
		return fail("chat not allowed by MCP_WHATSAPP_CHAT_ALLOWLIST")
	}
	path, mediaType, filename, err := h.downloadMedia(ctx, in.ChatJID, in.MessageID)
	if err != nil {
		return fail("%v", err)
	}
	return ok(map[string]any{"message": "media downloaded", "file_path": path, "media_type": mediaType, "filename": filename})
}

func (h *Handler) toolEditMessage(ctx context.Context, req *mcp.CallToolRequest, in editMessageIn) (*mcp.CallToolResult, any, error) {
	if in.MessageID == "" || in.ChatJID == "" || in.NewText == "" {
		return fail("message_id, chat_jid and new_text are required")
	}
	if guard := h.guarded(jidUserPart(in.ChatJID)); guard != "" {
		return fail("%s", guard)
	}
	if err := h.editMessage(ctx, in.ChatJID, in.MessageID, in.NewText); err != nil {
		return fail("failed to edit message: %v", err)
	}
	return ok(map[string]any{"message": "message edited", "message_id": in.MessageID})
}

func (h *Handler) toolDeleteMessage(ctx context.Context, req *mcp.CallToolRequest, in deleteMessageIn) (*mcp.CallToolResult, any, error) {
	if in.MessageID == "" || in.ChatJID == "" {
		return fail("message_id and chat_jid are required")
	}
	forMe := in.ForMe == nil || *in.ForMe
	if guard := h.guarded(jidUserPart(in.ChatJID)); guard != "" {
		return fail("%s", guard)
	}
	if err := h.deleteMessage(ctx, in.ChatJID, in.MessageID, forMe); err != nil {
		return fail("failed to delete message: %v", err)
	}
	mode := "for me"
	if !forMe {
		mode = "for everyone"
	}
	return ok(map[string]any{"message": "message deleted " + mode, "message_id": in.MessageID})
}

func (h *Handler) toolTranscribeAudio(ctx context.Context, req *mcp.CallToolRequest, in transcribeIn) (*mcp.CallToolResult, any, error) {
	if in.MessageID == "" || in.ChatJID == "" {
		return fail("message_id and chat_jid are required")
	}
	if h.chatBlocked(in.ChatJID) {
		return fail("chat not allowed by MCP_WHATSAPP_CHAT_ALLOWLIST")
	}
	if h.cfg.TranscribeURL == "" {
		return fail("transcription not configured: set MCP_WHATSAPP_TRANSCRIBE_KEY for Groq or MCP_WHATSAPP_TRANSCRIBE_URL for a compatible endpoint")
	}
	path, mediaType, _, err := h.downloadMedia(ctx, in.ChatJID, in.MessageID)
	if err != nil {
		return fail("%v", err)
	}
	if mediaType != "audio" {
		return fail("message media is %q, not audio", mediaType)
	}
	text, err := transcribeFile(ctx, h.cfg, path)
	if err != nil {
		return fail("transcription failed: %v", err)
	}
	return ok(map[string]any{"text": text, "file_path": path})
}

func clampInt(v, def, max int) int {
	if v <= 0 {
		return def
	}
	if v > max {
		return max
	}
	return v
}
