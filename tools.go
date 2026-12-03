package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"time"

	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// RegisterTools registers all WhatsApp MCP tools.
func (h *Handler) RegisterTools(server *mcp.Server) {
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
		Name:        "send_message",
		Description: "Send a WhatsApp text message to a person or group. Recipient is a phone number (country code, no +) or a JID.",
	}, h.toolSendMessage)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "send_file",
		Description: "Send an image, video, audio or document file via WhatsApp with an optional caption.",
	}, h.toolSendFile)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "send_audio_message",
		Description: "Send any audio file as a playable WhatsApp voice note (converted to Opus via ffmpeg when needed).",
	}, h.toolSendAudioMessage)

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
	Recipient string `json:"recipient" jsonschema:"phone number (country code, no +) or JID"`
	Message   string `json:"message" jsonschema:"the text to send"`
}

type sendFileIn struct {
	Recipient string `json:"recipient" jsonschema:"phone number (country code, no +) or JID"`
	MediaPath string `json:"media_path" jsonschema:"absolute path of the file to send"`
	Caption   string `json:"caption,omitempty" jsonschema:"optional caption"`
}

type sendAudioIn struct {
	Recipient string `json:"recipient" jsonschema:"phone number (country code, no +) or JID"`
	MediaPath string `json:"media_path" jsonschema:"absolute path of the audio file"`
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
	b, err := json.Marshal(v)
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
	if h.client == nil || !h.client.IsConnected() {
		return "not connected to WhatsApp; pair first with `mcp-whatsapp pair`"
	}
	if !h.cfg.allowed(recipientUser) {
		return "recipient not allowed by MCP_WHATSAPP_ALLOWLIST"
	}
	return ""
}

// msgToMap renders a message row for tool output.
func msgToMap(m *MsgRow) map[string]any {
	out := map[string]any{
		"id":           m.ID,
		"chat_jid":     m.ChatJID,
		"timestamp":    isoTime(m.Timestamp),
		"sender":       m.Sender,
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
	}
	return out
}

// --- read tools ---

func (h *Handler) toolSearchContacts(ctx context.Context, req *mcp.CallToolRequest, in searchContactsIn) (*mcp.CallToolResult, any, error) {
	if in.Query == "" {
		return fail("query is required")
	}
	contacts, err := h.store.SearchContacts(ctx, in.Query)
	if err != nil {
		return fail("database error: %v", err)
	}
	if contacts == nil {
		contacts = []map[string]any{}
	}
	return ok(map[string]any{"contacts": contacts})
}

func (h *Handler) toolListMessages(ctx context.Context, req *mcp.CallToolRequest, in listMessagesIn) (*mcp.CallToolResult, any, error) {
	rows, err := h.store.ListMessages(ctx, in.After, in.Before, in.Sender, in.ChatJID, in.Query, in.Limit, in.Page)
	if err != nil {
		return fail("%v", err)
	}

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
	if chats == nil {
		chats = []map[string]any{}
	}
	return ok(map[string]any{"chats": chats})
}

func (h *Handler) toolGetChat(ctx context.Context, req *mcp.CallToolRequest, in getChatIn) (*mcp.CallToolResult, any, error) {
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
	chats, err := h.store.SearchContacts(ctx, in.SenderPhoneNumber)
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
	chat, err := h.store.GetChat(ctx, in.SenderPhoneNumber+"@s.whatsapp.net", true)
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
	msg, err := h.store.GetLastInteraction(ctx, in.JID)
	if err != nil {
		return fail("database error: %v", err)
	}
	if msg == nil {
		return fail("no interaction found with %s", in.JID)
	}
	return ok(msgToMap(msg))
}

func (h *Handler) toolGetMessageContext(ctx context.Context, req *mcp.CallToolRequest, in messageContextIn) (*mcp.CallToolResult, any, error) {
	if in.MessageID == "" || in.ChatJID == "" {
		return fail("message_id and chat_jid are required")
	}
	target, err := h.store.GetMessage(ctx, in.ChatJID, in.MessageID)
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
	row, err := h.sendText(ctx, j, in.Message)
	if err != nil {
		return fail("failed to send message: %v", err)
	}
	return ok(map[string]any{"message": "sent", "message_id": row.ID, "chat_jid": row.ChatJID})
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
	row, err := h.sendFile(ctx, j, in.MediaPath, in.Caption)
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
	row, err := h.sendVoiceNote(ctx, j, in.MediaPath)
	if err != nil {
		return fail("failed to send audio message: %v", err)
	}
	return ok(map[string]any{"message": "voice note sent", "message_id": row.ID, "chat_jid": row.ChatJID})
}

func (h *Handler) toolDownloadMedia(ctx context.Context, req *mcp.CallToolRequest, in downloadMediaIn) (*mcp.CallToolResult, any, error) {
	if in.MessageID == "" || in.ChatJID == "" {
		return fail("message_id and chat_jid are required")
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
	if h.cfg.TranscribeURL == "" {
		return fail("transcription not configured: set MCP_WHATSAPP_TRANSCRIBE_URL and MCP_WHATSAPP_TRANSCRIBE_KEY (OpenAI-compatible endpoint)")
	}
	path, mediaType, _, err := h.downloadMedia(ctx, in.ChatJID, in.MessageID)
	if err != nil {
		return fail("%v", err)
	}
	if mediaType != "audio" {
		return fail("message media is %q, not audio", mediaType)
	}
	text, err := transcribeFile(h.cfg, path)
	if err != nil {
		return fail("transcription failed: %v", err)
	}
	return ok(map[string]any{"text": text, "file_path": path})
}

// transcribeFile posts an audio file to an OpenAI-compatible transcription
// endpoint (OpenAI, Groq, local whisper server, ...).
func transcribeFile(cfg Config, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("model", cfg.TranscribeModel); err != nil {
		return "", err
	}
	if err := writer.WriteField("response_format", "json"); err != nil {
		return "", err
	}
	part, err := writer.CreateFormFile("file", path)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(part, f); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequest(http.MethodPost, cfg.TranscribeURL, &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if cfg.TranscribeKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.TranscribeKey)
	}

	client := &http.Client{Timeout: 120 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, preview(string(data), ""))
	}
	var out struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return "", fmt.Errorf("unexpected response format: %v", err)
	}
	return out.Text, nil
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
