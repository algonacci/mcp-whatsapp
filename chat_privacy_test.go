package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow"
	waStore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

func TestConfirmedLocalChatDeletionAndReplayGuard(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	chat, other := "1234@s.whatsapp.net", "4321@s.whatsapp.net"
	h := testHandler(Config{StoreDir: t.TempDir(), Profile: "private", ChatAllowlist: map[string]bool{"1234": true}})
	h.store = testStore(t)
	for _, jid := range []string{chat, other} {
		if err := h.store.StoreMessage(ctx, &MsgRow{ID: "image", ChatJID: jid, Content: "private fixture", Timestamp: 20, MediaType: "image"}); err != nil {
			t.Fatal(err)
		}
		dir, err := h.mediaDir(jid)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "attachment"), []byte("test media"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.store.db.ExecContext(ctx, `INSERT INTO message_transcripts VALUES(?,?,?)`, chat, "image", "cached text"); err != nil {
		t.Fatal(err)
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "delete-test"}, nil)
	h.RegisterTools(server)
	ct, st := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "operator"}, &mcp.ClientOptions{ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}, nil
	}})
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "delete_local_chat", Arguments: map[string]any{"chat_jid": chat}})
	if out := voiceToolResult(t, res, err); out["messages_removed"] != float64(1) || out["media_cleanup_pending"] != false {
		t.Fatalf("unexpected delete result %v", out)
	}
	if _, err := os.Stat(filepath.Join(h.cfg.StoreDir, "media", sanitizePathSegment(chat))); !os.IsNotExist(err) {
		t.Fatal("target cache still exists")
	}
	if _, err := os.Stat(filepath.Join(h.cfg.StoreDir, "media", sanitizePathSegment(other), "attachment")); err != nil {
		t.Fatal("other chat cache was removed", err)
	}
	if row, _ := h.store.GetMessage(ctx, other, "image"); row == nil {
		t.Fatal("other chat was erased")
	}
	var transcripts int
	if err := h.store.db.QueryRowContext(ctx, `SELECT count(*) FROM message_transcripts WHERE chat_jid=?`, chat).Scan(&transcripts); err != nil || transcripts != 0 {
		t.Fatal("purged transcript still exists")
	}
	if err := h.store.StoreMessage(ctx, &MsgRow{ID: "image", ChatJID: chat, Content: "replayed", Timestamp: 20}); err != nil {
		t.Fatal(err)
	}
	if row, _ := h.store.GetMessage(ctx, chat, "image"); row != nil {
		t.Fatal("purged history resurfaced")
	}
	if err := h.store.StoreMessage(ctx, &MsgRow{ID: "new", ChatJID: chat, Content: "new", Timestamp: time.Now().Unix() + 1}); err != nil {
		t.Fatal(err)
	}
	if row, _ := h.store.GetMessage(ctx, chat, "new"); row == nil {
		t.Fatal("new messages were blocked")
	}
}

type blockTestNet struct {
	fakeNet
	blocked []types.JID
}

func (n *blockTestNet) UpdateBlocklist(_ context.Context, jid types.JID, action events.BlocklistChangeAction, _ string) (*types.Blocklist, error) {
	if action == events.BlocklistChangeActionBlock {
		n.blocked = append(n.blocked, jid)
	}
	return &types.Blocklist{}, nil
}

func TestBlockBindsApprovalAndConsumesItOnce(t *testing.T) {
	ctx := context.Background()
	jid := types.NewJID("1234", types.DefaultUserServer)
	permitted := map[string]bool{jid.User: true, "4321": true}
	h := testHandler(Config{Advanced: true, Profile: "work", Allowlist: permitted, ChatAllowlist: permitted})
	h.store = testStore(t)
	n := &blockTestNet{fakeNet: fakeNet{connected: true}}
	h.setNet(n)
	device := *waStore.NoopDevice
	own := types.NewJID("9281", types.DefaultUserServer)
	device.ID = &own
	h.setClient(whatsmeow.NewClient(&device, waLog.Noop))
	req := advancedRequest{Action: "block_contact", Chat: jid, Grant: "test-host-grant"}
	if _, err := h.store.db.ExecContext(ctx, `INSERT INTO operator_approvals VALUES(?,?,?)`, req.Grant, approvalBinding(h.cfg.Profile, req), time.Now().Add(time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	other := req
	other.Chat = types.NewJID("4321", types.DefaultUserServer)
	if _, err := h.requestAdvanced(ctx, other); err == nil || len(n.blocked) != 0 {
		t.Fatal("approval applied to a different contact")
	}
	if _, err := h.requestAdvanced(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := h.requestAdvanced(ctx, req); err == nil || len(n.blocked) != 1 || n.blocked[0] != jid {
		t.Fatal("approval was replayed or the wrong contact was blocked")
	}
}
