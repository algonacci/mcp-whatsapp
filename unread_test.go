package main

import (
	"context"
	"testing"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func TestUnreadTrackingUsesOwnReceiptsAndLiveMessages(t *testing.T) {
	ctx := context.Background()
	h := testHandler(Config{})
	h.store = testStore(t)
	chat := types.NewJID("1234", types.DefaultUserServer)
	for id, ts := range map[string]int64{"history": 1, "mention": 2, "already-read": 3} {
		if err := h.store.StoreMessage(ctx, &MsgRow{ChatJID: chat.String(), ID: id, Timestamp: ts, Content: id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.store.observeIncoming(ctx, chat.String(), "mention", true); err != nil {
		t.Fatal(err)
	}
	receipt := &events.Receipt{MessageSource: types.MessageSource{Chat: chat}, MessageIDs: []types.MessageID{"mention"}, Type: types.ReceiptTypeRead}
	h.observeOwnReceipt(ctx, receipt)
	if n, m, err := h.store.unreadCounts(ctx, chat.String()); err != nil || n != 1 || m != 1 {
		t.Fatalf("other user's receipt changed unread counts: %d %d %v", n, m, err)
	}
	receipt.IsFromMe = true
	receipt.MessageIDs = []types.MessageID{"already-read"}
	h.observeOwnReceipt(ctx, receipt)
	if err := h.store.observeIncoming(ctx, chat.String(), "already-read", true); err != nil {
		t.Fatal(err)
	}
	if err := h.store.recordReadThrough(ctx, chat.String(), 2); err != nil {
		t.Fatal(err)
	}
	if n, m, err := h.store.unreadCounts(ctx, chat.String()); err != nil || n != 0 || m != 0 {
		t.Fatalf("older or already-read data counted unread: %d %d %v", n, m, err)
	}
}
