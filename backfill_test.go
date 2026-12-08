package main

import (
	"context"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	waCommon "go.mau.fi/whatsmeow/proto/waCommon"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	waHistory "go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	waStore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

type historyNet struct {
	fakeNet
	extra     whatsmeow.SendRequestExtra
	sent      *waE2E.Message
	downloads int
}

func (n *historyNet) Download(ctx context.Context, msg whatsmeow.DownloadableMessage) ([]byte, error) {
	n.downloads++
	return n.fakeNet.Download(ctx, msg)
}

func (n *historyNet) SendMessage(ctx context.Context, chat types.JID, msg *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	n.sent = msg
	n.extra = extra[0]
	return n.fakeNet.SendMessage(ctx, chat, msg, extra...)
}

func TestBackfillIsScopedAndCorrelated(t *testing.T) {
	ctx := context.Background()
	chat := types.NewJID("1234", types.DefaultUserServer)
	h := testHandler(Config{Advanced: true, ChatAllowlist: map[string]bool{chat.User: true}, Allowlist: map[string]bool{chat.User: true}})
	h.store = testStore(t)
	n := &historyNet{fakeNet: fakeNet{connected: true}}
	h.setNet(n)
	d := *waStore.NoopDevice
	d.ID = &chat
	h.setClient(whatsmeow.NewClient(&d, waLog.Noop))
	if err := h.store.StoreMessage(ctx, &MsgRow{ChatJID: chat.String(), ID: "anchor", Timestamp: 90, Content: "anchor"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.requestAdvanced(ctx, advancedRequest{Action: "backfill", Chat: chat, Count: 51}); err == nil {
		t.Fatal("unbounded backfill allowed")
	}
	if _, err := h.requestAdvanced(ctx, advancedRequest{Action: "backfill", Chat: chat, Count: 1}); err != nil {
		t.Fatal(err)
	}
	if req := n.sent.GetProtocolMessage().GetPeerDataOperationRequestMessage().GetHistorySyncOnDemandRequest(); !n.extra.Peer || req.GetChatJID() != chat.String() || req.GetOldestMsgID() != "anchor" || req.GetOnDemandMsgCount() != 1 {
		t.Fatal("request was not bounded to the exact chat and anchor")
	}
	if _, err := h.requestAdvanced(ctx, advancedRequest{Action: "backfill", Chat: chat, Count: 1}); err == nil || n.sends.Load() != 1 {
		t.Fatal("backfill quota was bypassed")
	}
	other := "9999@s.whatsapp.net"
	wmi := func(jid, id string, ts uint64) *waHistory.HistorySyncMsg {
		return &waHistory.HistorySyncMsg{Message: &waWeb.WebMessageInfo{Key: &waCommon.MessageKey{ID: proto.String(id), RemoteJID: proto.String(jid)}, MessageTimestamp: proto.Uint64(ts), Message: &waE2E.Message{Conversation: proto.String(id)}}}
	}
	evt := &events.HistorySync{Data: &waHistory.HistorySync{SyncType: waHistory.HistorySync_ON_DEMAND.Enum(), Conversations: []*waHistory.Conversation{
		{ID: proto.String(other), Messages: []*waHistory.HistorySyncMsg{wmi(other, "foreign", 10)}},
		{ID: proto.String(chat.String()), Messages: []*waHistory.HistorySyncMsg{wmi(chat.String(), "too-new", 120), wmi(chat.String(), "old", 60), wmi(chat.String(), "overflow", 50)}},
	}}}
	h.handleHistorySync(evt)
	if row, _ := h.store.GetMessage(ctx, chat.String(), "old"); row != nil {
		t.Fatal("unsolicited history was imported")
	}
	h.processHistoryNotification(ctx, h.wa(), &events.Message{Info: types.MessageInfo{MessageSource: types.MessageSource{IsFromMe: true}}, Message: &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{HistorySyncNotification: &waE2E.HistorySyncNotification{
		SyncType: waE2E.HistorySyncType_ON_DEMAND.Enum(), OriginalMessageID: proto.String("unsolicited-notification"),
	}}}})
	if n.downloads != 0 {
		t.Fatal("uncorrelated history notification caused a download")
	}
	evt.Notification = &waE2E.HistorySyncNotification{SyncType: waE2E.HistorySyncType_ON_DEMAND.Enum(), OriginalMessageID: proto.String(n.extra.ID)}
	h.handleHistorySync(evt)
	h.handleHistorySync(evt)
	if row, err := h.store.GetMessage(ctx, chat.String(), "old"); err != nil || row == nil {
		t.Fatalf("correlated history was not imported: %v", err)
	}
	for _, id := range []string{"too-new", "overflow"} {
		if row, _ := h.store.GetMessage(ctx, chat.String(), id); row != nil {
			t.Fatalf("imported %s", id)
		}
	}
	if row, _ := h.store.GetMessage(ctx, other, "foreign"); row != nil {
		t.Fatal("imported a different chat")
	}
	if n, m, err := h.store.unreadCounts(ctx, chat.String()); err != nil || n != 0 || m != 0 {
		t.Fatal("backfill affected unread state")
	}
}

func TestAdvancedQuotaPersistsAcrossConnections(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	a, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	now := time.Now()
	if err := a.claimAdvanced(ctx, "backfill", 1, now); err != nil {
		t.Fatal(err)
	}
	if err := b.claimAdvanced(ctx, "backfill", 1, now.Add(time.Second)); err == nil {
		t.Fatal("second store connection bypassed quota")
	}
	if err := b.claimAdvanced(ctx, "backfill", 1, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
}
