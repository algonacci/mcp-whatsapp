package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type exportHistoryIn struct {
	ChatJID string `json:"chat_jid,omitempty" jsonschema:"stored chat JID; omit to export all visible chats"`
}

func (h *Handler) toolExportHistory(ctx context.Context, _ *mcp.CallToolRequest, in exportHistoryIn) (*mcp.CallToolResult, any, error) {
	chat := strings.TrimSpace(in.ChatJID)
	if chat != "" && h.chatBlocked(chat) {
		return fail("chat not allowed by MCP_WHATSAPP_CHAT_ALLOWLIST")
	}
	path, count, err := h.exportHistoryFile(ctx, chat)
	if err != nil {
		return fail("failed to export history: %v", err)
	}
	return ok(map[string]any{"file_path": path, "message_count": count})
}

func (h *Handler) exportHistoryFile(ctx context.Context, chat string) (string, int, error) {
	dir, err := filepath.Abs(filepath.Join(h.cfg.StoreDir, "exports"))
	if err != nil {
		return "", 0, err
	}
	if err := mkdirPrivate(dir); err != nil {
		return "", 0, err
	}
	stamp := time.Now().UTC().Format("20060102T150405.000000000Z")
	f, err := os.CreateTemp(dir, ".history-"+stamp+"-*.tmp")
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(f.Name())
	count, writeErr := h.writeHistory(ctx, f, chat)
	closeErr := f.Close()
	if writeErr != nil {
		return "", 0, writeErr
	}
	if closeErr != nil {
		return "", 0, closeErr
	}
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f.Name()), "."), ".tmp") + ".json"
	path := filepath.Join(dir, name)
	if err := os.Rename(f.Name(), path); err != nil {
		return "", 0, err
	}
	return path, count, nil
}

func (h *Handler) writeHistory(ctx context.Context, dst io.Writer, chat string) (int, error) {
	query := `SELECT ` + msgCols + ` FROM messages WHERE messages.deleted = 0`
	var args []any
	if chat != "" {
		query += ` AND messages.chat_jid = ?`
		args = append(args, chat)
	}
	rows, err := h.store.db.QueryContext(ctx, query+` ORDER BY messages.timestamp, messages.rowid`, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	buf := bufio.NewWriter(dst)
	if _, err := buf.WriteString("{\"messages\":[\n"); err != nil {
		return 0, err
	}
	encoder := json.NewEncoder(buf)
	count := 0
	for rows.Next() {
		msg, err := scanMessage(rows)
		if err != nil {
			return 0, err
		}
		if h.chatBlocked(msg.ChatJID) {
			continue
		}
		if count > 0 {
			if _, err := buf.WriteString(",\n"); err != nil {
				return 0, err
			}
		}
		msg.QuotedText = "" // Retain the reply reference without copying text from potentially revoked messages.
		if err := encoder.Encode(msgToMap(msg)); err != nil {
			return 0, err
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if _, err := buf.WriteString("]}\n"); err != nil {
		return 0, err
	}
	return count, buf.Flush()
}
