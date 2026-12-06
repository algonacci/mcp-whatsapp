package main

// digest.go implements `mcp-whatsapp digest`: an offline, read-only MCP
// surface over the message store, scoped to exactly one chat. It never opens
// a WhatsApp connection, so it cannot send, mark read, or download media, and
// the store is opened in SQLite read-only mode. Give this server to agent jobs
// that process untrusted message content (e.g. chat summarization) so they
// hold no write tools and no live session. Find the chat JID with the main
// server's list_chats first; the scope must match the stored chat_jid form.

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// digestScope is the single chat the digest server can read. It is resolved
// once at startup and never taken from a tool argument.
type digestScope struct {
	store *Store
	jid   string
}

// newDigestScope normalizes a phone number or chat JID into the stored
// chat_jid form. Group and broadcast ids must be passed as full JIDs.
func newDigestScope(store *Store, cfg Config, raw string) (*digestScope, error) {
	jid, err := parseRecipient(raw)
	if err != nil {
		return nil, err
	}
	if jid.User == "" || jid.Server == "" {
		return nil, fmt.Errorf("chat is required (phone number or chat JID)")
	}
	scoped := jid.ToNonAD().String()
	if !cfg.chatAllowed(scoped) {
		return nil, fmt.Errorf("chat not allowed by MCP_WHATSAPP_CHAT_ALLOWLIST")
	}
	return &digestScope{store: store, jid: scoped}, nil
}

// runDigest serves the offline read-only MCP surface. It requires an existing
// store (run the main server or `pair` first) and never writes to it.
func runDigest(cfg Config, raw string, logf *log.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	store, err := OpenStoreReadOnly(cfg.StoreDir)
	if err != nil {
		return err
	}
	defer store.Close()

	scope, err := newDigestScope(store, cfg, raw)
	if err != nil {
		return err
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "mcp-whatsapp-digest", Version: version}, nil)
	scope.registerTools(server)
	logf.Printf("digest MCP ready (offline, read-only)")
	return server.Run(ctx, &mcp.StdioTransport{})
}

// registerTools exposes only store-backed reads scoped to one chat.
func (d *digestScope) registerTools(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{
		Name: "list_messages",
		Description: "List stored messages of the scoped chat, oldest first. " +
			"Read-only and offline: WhatsApp servers are never contacted. " +
			"Deleted messages and messages without text or caption are excluded.",
	}, d.toolListMessages)

	mcp.AddTool(server, &mcp.Tool{
		Name: "chat_info",
		Description: "Get the scoped chat's name, JID, stored message count and latest " +
			"message time. Read-only and offline.",
	}, d.toolChatInfo)

	mcp.AddTool(server, &mcp.Tool{
		Name: "get_context",
		Description: "Get messages immediately before and after one message of the " +
			"scoped chat, to resolve quoted replies and references. Read-only and offline.",
	}, d.toolGetContext)
}

type digestListIn struct {
	After  string `json:"after,omitempty" jsonschema:"ISO-8601 timestamp: only messages strictly after this"`
	Before string `json:"before,omitempty" jsonschema:"ISO-8601 timestamp: only messages strictly before this"`
	Query  string `json:"query,omitempty" jsonschema:"optional content filter (prefix matching)"`
	Limit  int    `json:"limit,omitempty" jsonschema:"maximum messages per page (default 20)"`
	Page   int    `json:"page,omitempty" jsonschema:"page number, 0-based"`
}

type digestContextIn struct {
	MessageID string `json:"message_id" jsonschema:"message ID to anchor around"`
	Before    *int   `json:"before,omitempty" jsonschema:"messages before the anchor (default 5, 0 for none, max 20)"`
	After     *int   `json:"after,omitempty" jsonschema:"messages after the anchor (default 5, 0 for none, max 20)"`
}

func (d *digestScope) toolListMessages(ctx context.Context, _ *mcp.CallToolRequest, in digestListIn) (*mcp.CallToolResult, any, error) {
	rows, err := d.store.ListDigestMessages(ctx, d.jid, in.After, in.Before, in.Query, in.Limit, in.Page)
	if err != nil {
		return fail("database error: %v", err)
	}
	out, err := d.render(ctx, rows)
	if err != nil {
		return fail("database error: %v", err)
	}
	return ok(map[string]any{"chat_jid": d.jid, "messages": out})
}

// render drops quoted_text whose source message was deleted, so a revoked
// message cannot be read back through a reply that quoted it.
func (d *digestScope) render(ctx context.Context, rows []*MsgRow) ([]map[string]any, error) {
	var quoted []string
	for _, m := range rows {
		if m.QuotedID != "" {
			quoted = append(quoted, m.QuotedID)
		}
	}
	deleted, err := d.store.DeletedIDs(ctx, d.jid, quoted)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, m := range rows {
		r := msgToMap(m)
		if deleted[m.QuotedID] {
			delete(r, "quoted_text")
		}
		out = append(out, r)
	}
	return out, nil
}

// contextCount defaults an omitted count to 5 and keeps an explicit 0.
func contextCount(v *int) int {
	switch {
	case v == nil:
		return 5
	case *v < 0:
		return 0
	case *v > 20:
		return 20
	}
	return *v
}

func (d *digestScope) toolChatInfo(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	count, latest, err := d.store.ChatStats(ctx, d.jid)
	if err != nil {
		return fail("database error: %v", err)
	}
	return ok(map[string]any{
		"chat_jid":        d.jid,
		"name":            d.store.GetChatName(ctx, d.jid),
		"message_count":   count,
		"last_message_at": isoTime(latest),
	})
}

func (d *digestScope) toolGetContext(ctx context.Context, _ *mcp.CallToolRequest, in digestContextIn) (*mcp.CallToolResult, any, error) {
	if in.MessageID == "" {
		return fail("message_id is required")
	}
	target, err := d.store.GetMessage(ctx, d.jid, in.MessageID)
	if err != nil {
		return fail("database error: %v", err)
	}
	if target == nil || target.Deleted {
		return fail("message %s not found in the scoped chat", in.MessageID)
	}
	var before, after []*MsgRow
	if n := contextCount(in.Before); n > 0 {
		if before, err = d.store.DigestNeighbors(ctx, d.jid, target.ID, true, n); err != nil {
			return fail("database error: %v", err)
		}
	}
	if n := contextCount(in.After); n > 0 {
		if after, err = d.store.DigestNeighbors(ctx, d.jid, target.ID, false, n); err != nil {
			return fail("database error: %v", err)
		}
	}
	rows := append(append(before, target), after...)
	out, err := d.render(ctx, rows)
	if err != nil {
		return fail("database error: %v", err)
	}
	return ok(map[string]any{"chat_jid": d.jid, "messages": out})
}
