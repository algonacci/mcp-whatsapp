package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	waStore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
)

type mediaReplyNet struct {
	fakeNet
	message *waE2E.Message
}

func (f *mediaReplyNet) SendMessage(_ context.Context, chat types.JID, msg *waE2E.Message, _ ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	f.message = msg
	return whatsmeow.SendResponse{Chat: chat, ID: fmt.Sprint("sent-", f.sends.Add(1)), Timestamp: time.Unix(1800000000, 0)}, nil
}

type mediaReplyLIDs struct {
	waStore.LIDStore
	lid types.JID
}

func (m mediaReplyLIDs) GetLIDForPN(context.Context, types.JID) (types.JID, error) {
	return m.lid, nil
}

func TestMediaReplyTools(t *testing.T) {
	ctx := context.Background()
	h := testHandler(Config{})
	h.store = testStore(t)
	net := &mediaReplyNet{fakeNet: fakeNet{connected: true}}
	h.setNet(net)
	chat := anyRecipient.String()
	if err := h.store.StoreMessage(ctx, &MsgRow{ChatJID: chat, ID: "target", Sender: chat, Content: "quoted text"}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, tc := range []struct {
		name     string
		data     string
		voice    bool
		kind     string
		getQuote func(*waE2E.Message) *waE2E.ContextInfo
	}{
		{"photo.png", "\x89PNG\r\n\x1a\n", false, "image", func(m *waE2E.Message) *waE2E.ContextInfo { return m.GetImageMessage().GetContextInfo() }},
		{"video.mp4", "\x00\x00\x00\x18ftypmp42", false, "video", func(m *waE2E.Message) *waE2E.ContextInfo { return m.GetVideoMessage().GetContextInfo() }},
		{"audio.wav", "RIFF    WAVEfmt ", false, "audio", func(m *waE2E.Message) *waE2E.ContextInfo { return m.GetAudioMessage().GetContextInfo() }},
		{"file.txt", "hello", false, "document", func(m *waE2E.Message) *waE2E.ContextInfo { return m.GetDocumentMessage().GetContextInfo() }},
		{"voice.ogg", "OggS\x00\x00", true, "audio", func(m *waE2E.Message) *waE2E.ContextInfo { return m.GetAudioMessage().GetContextInfo() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, tc.name)
			if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
				t.Fatal(err)
			}
			var sent map[string]any
			if tc.voice {
				res, _, err := h.toolSendAudioMessage(ctx, nil, sendAudioIn{Recipient: chat, MediaPath: path, ReplyTo: "target"})
				sent = voiceToolResult(t, res, err)
				if !net.message.GetAudioMessage().GetPTT() {
					t.Fatal("quoted voice note lost PTT")
				}
			} else {
				res, _, err := h.toolSendFile(ctx, nil, sendFileIn{Recipient: chat, MediaPath: path, Caption: "caption", ReplyTo: "target"})
				sent = voiceToolResult(t, res, err)
			}
			quote := tc.getQuote(net.message)
			if quote.GetStanzaID() != "target" || quote.GetParticipant() != chat || quote.GetQuotedMessage().GetConversation() != "quoted text" {
				t.Fatalf("unexpected quoted context: %v", quote)
			}
			parsed := extractMessageData(net.message)
			if parsed.mediaType != tc.kind || parsed.quotedID != "target" || parsed.quotedText != "quoted text" {
				t.Fatalf("media quote did not survive event extraction: %+v", parsed)
			}
			row, err := h.store.GetMessage(ctx, chat, sent["message_id"].(string))
			if err != nil || row == nil || row.QuotedID != "target" || row.Filename != tc.name {
				t.Fatalf("sent row not recorded as a reply: %v, %v", row, err)
			}
		})
	}
	res, _, err := h.toolSendFile(ctx, nil, sendFileIn{Recipient: chat, MediaPath: filepath.Join(dir, "file.txt")})
	voiceToolResult(t, res, err)
	if net.message.GetDocumentMessage().GetContextInfo() != nil {
		t.Fatal("regular send unexpectedly quoted a message")
	}
}

func TestMediaReplyScope(t *testing.T) {
	ctx := context.Background()
	h := testHandler(Config{})
	h.store = testStore(t)
	net := &mediaReplyNet{fakeNet: fakeNet{connected: true}}
	h.setNet(net)
	lid := types.NewJID("22000042", types.HiddenUserServer)
	device := *waStore.NoopDevice
	device.LIDs = mediaReplyLIDs{LIDStore: device.LIDs, lid: lid}
	h.setClient(whatsmeow.NewClient(&device, waLog.Noop))
	for _, row := range []*MsgRow{
		{ChatJID: lid.String(), ID: "alternate", Content: "allowed alternate"},
		{ChatJID: "12039@g.us", ID: "foreign", Content: "not from this chat"},
		{ChatJID: anyRecipient.String(), ID: "deleted", Content: "revoked", Deleted: true},
	} {
		if err := h.store.StoreMessage(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if row, err := h.mediaReplyTarget(ctx, anyRecipient, "alternate"); err != nil || row == nil || row.ChatJID != lid.String() {
		t.Fatalf("mapped LID quote not found: %v, %v", row, err)
	}
	for _, id := range []string{"foreign", "deleted", "missing"} {
		res, _, err := h.toolSendFile(ctx, nil, sendFileIn{Recipient: anyRecipient.String(), MediaPath: "ignored", ReplyTo: id})
		if err != nil || res == nil || len(res.Content) == 0 || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "unavailable in this chat") {
			t.Fatalf("unexpected result for %s: %v, %v", id, res, err)
		}
	}
	h.cfg.ChatAllowlist = parseAllowlist("12039@g.us")
	if _, err := h.mediaReplyTarget(ctx, anyRecipient, "alternate"); err == nil {
		t.Fatal("reply bypassed the read allowlist")
	}
	if net.uploads.Load() != 0 || net.sends.Load() != 0 {
		t.Fatal("invalid quote attempted a media upload or send")
	}
}
