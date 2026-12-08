package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestExportHistoryTool(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	allowed, blocked := "620004@s.whatsapp.net", "620005@s.whatsapp.net"
	h := testHandler(Config{StoreDir: t.TempDir(), ReadOnly: true, ChatAllowlist: parseAllowlist(allowed)})
	h.store = testStore(t)
	for i := 65; i >= 1; i-- {
		row := &MsgRow{ChatJID: allowed, ID: fmt.Sprint(i), MessageType: "text", Content: "export this", Timestamp: int64(i)}
		if err := h.store.StoreMessage(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []*MsgRow{
		{ChatJID: allowed, ID: "deleted", Content: "revoked private content", Deleted: true},
		{ChatJID: allowed, ID: "media", Content: "caption", MediaType: "image", Filename: "photo.png", MediaKey: []byte("raw media key"),
			DirectPath: "/private-direct-path", Timestamp: 66, QuotedID: "deleted", QuotedText: "revoked private content"},
		{ChatJID: blocked, ID: "blocked", Content: "hidden chat content"},
	} {
		if err := h.store.StoreMessage(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "history-test", Version: "1"}, nil)
	h.RegisterTools(server)
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clientSession.Close()

	paths := map[string]bool{}
	for _, args := range []map[string]any{{}, {"chat_jid": allowed}} {
		res, err := clientSession.CallTool(ctx, &mcp.CallToolParams{Name: "export_history", Arguments: args})
		result := voiceToolResult(t, res, err)
		path := result["file_path"].(string)
		if filepath.Dir(path) != filepath.Join(h.cfg.StoreDir, "exports") || filepath.Ext(path) != ".json" || paths[path] || result["message_count"] != float64(66) {
			t.Fatalf("bad export result: %v", result)
		}
		paths[path] = true
		if runtime.GOOS != "windows" {
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("export file permissions: %v, %v", info, err)
			}
		}
		payload, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var export struct{ Messages []map[string]any }
		if err := json.Unmarshal(payload, &export); err != nil || len(export.Messages) != 66 {
			t.Fatalf("unexpected export contents: %d messages, %v", len(export.Messages), err)
		}
		if export.Messages[0]["id"] != "1" || export.Messages[64]["id"] != "65" || export.Messages[65]["quoted_id"] != "deleted" || export.Messages[65]["filename"] != "photo.png" {
			t.Fatal("export lost order, reply ID, or media metadata")
		}
		for _, excluded := range []string{"hidden chat content", "revoked private content", "private-direct-path", "media_key", "quoted_text"} {
			if strings.Contains(string(payload), excluded) {
				t.Fatalf("export unexpectedly contains %q", excluded)
			}
		}
	}
	res, err := clientSession.CallTool(ctx, &mcp.CallToolParams{Name: "export_history", Arguments: map[string]any{"chat_jid": blocked}})
	if err != nil || res == nil || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "not allowed") {
		t.Fatalf("blocked chat export was not denied: %v, %v", res, err)
	}
	entries, err := os.ReadDir(filepath.Join(h.cfg.StoreDir, "exports"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("unexpected extra export: %v, %v", entries, err)
	}
}

func TestExportHistoryCleansUpAfterCancellation(t *testing.T) {
	h := testHandler(Config{StoreDir: t.TempDir()})
	h.store = testStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := h.exportHistoryFile(ctx, ""); err == nil {
		t.Fatal("canceled export unexpectedly succeeded")
	}
	entries, err := os.ReadDir(filepath.Join(h.cfg.StoreDir, "exports"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("incomplete export was left on disk: %v, %v", entries, err)
	}
}
