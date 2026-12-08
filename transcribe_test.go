package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	waStore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

const testAudio = "synthetic Ogg audio"

type voiceDownloadNet struct {
	offlineNet
	calls    atomic.Int32
	download func(context.Context) ([]byte, error)
}

func (n *voiceDownloadNet) Download(ctx context.Context, _ whatsmeow.DownloadableMessage) ([]byte, error) {
	n.calls.Add(1)
	if n.download != nil {
		return n.download(ctx)
	}
	return []byte(testAudio), nil
}

func voiceTestHandler(t *testing.T, cfg Config) (*Handler, *voiceDownloadNet) {
	t.Helper()
	cfg.StoreDir = t.TempDir()
	cfg.Quiet = true
	s, err := OpenStore(cfg.StoreDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	h := testHandler(cfg)
	h.store = s
	h.setClient(whatsmeow.NewClient(waStore.NoopDevice, waLog.Noop))
	n := &voiceDownloadNet{}
	h.setNet(n)
	return h, n
}

func voiceEvent(id string, chat types.JID) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: anyRecipient},
			ID:            id,
			Timestamp:     time.Unix(1700000000, 0),
		},
		Message: &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
			PTT: proto.Bool(true), FileLength: proto.Uint64(uint64(len(testAudio))),
			MediaKey: []byte{1}, FileSHA256: []byte{2}, FileEncSHA256: []byte{3},
		}},
	}
}

func checkSTTRequest(t *testing.T, r *http.Request, key, model string) {
	t.Helper()
	auth := ""
	if key != "" {
		auth = "Bearer " + key
	}
	if r.Method != http.MethodPost || r.Header.Get("Authorization") != auth {
		t.Error("unexpected STT method or authorization")
	}
	f, header, err := r.FormFile("file")
	if err != nil {
		t.Error(err)
		return
	}
	defer f.Close()
	audio, err := io.ReadAll(f)
	if err != nil || string(audio) != testAudio || filepath.Ext(header.Filename) != ".ogg" {
		t.Errorf("unexpected STT audio in %q: %v", header.Filename, err)
	}
	if r.FormValue("model") != model || r.FormValue("response_format") != "json" {
		t.Error("unexpected STT model or response format")
	}
}

func voiceToolResult(t *testing.T, result *mcp.CallToolResult, err error) map[string]any {
	t.Helper()
	if err != nil || result == nil || len(result.Content) != 1 {
		t.Fatalf("tool result: %v, %v", result, err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &got); err != nil || got["success"] != true {
		t.Fatalf("tool response: %v, %v", got, err)
	}
	return got
}

func waitForVoiceJob(t *testing.T, q *voiceTranscriptionQueue) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		q.mu.Lock()
		done := len(q.pending) == 0
		q.mu.Unlock()
		if done {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("transcription queue did not drain")
}

func TestTranscriptionConfigAndManualTool(t *testing.T) {
	t.Setenv("MCP_WHATSAPP_TRANSCRIBE_URL", "")
	t.Setenv("MCP_WHATSAPP_TRANSCRIBE_MODEL", "")
	t.Setenv("MCP_WHATSAPP_TRANSCRIBE_KEY", " key-for-test ")
	if cfg := LoadConfig(); cfg.TranscribeURL != groqTranscribeURL || cfg.TranscribeModel != "whisper-large-v3" || cfg.TranscribeKey != "key-for-test" {
		t.Fatal("key-only config should use the Groq endpoint and default model")
	}
	t.Setenv("MCP_WHATSAPP_TRANSCRIBE_KEY", "  ")
	if cfg := LoadConfig(); cfg.TranscribeURL != "" || cfg.TranscribeKey != "" {
		t.Fatal("whitespace-only key enabled Groq")
	}
	var uploads atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uploads.Add(1)
		checkSTTRequest(t, r, "", "local-model")
		fmt.Fprint(w, `{"text":"manual transcript"}`)
	}))
	defer provider.Close()
	t.Setenv("MCP_WHATSAPP_TRANSCRIBE_URL", provider.URL)
	t.Setenv("MCP_WHATSAPP_TRANSCRIBE_MODEL", "local-model")
	cfg := LoadConfig()
	h, net := voiceTestHandler(t, cfg)
	queue, stop := h.startAutoTranscription(context.Background())
	defer stop()
	if queue != nil {
		t.Fatal("keyless endpoint started automatic transcription")
	}
	h.handleMessage(voiceEvent("manual", anyRecipient), queue)
	if uploads.Load() != 0 || net.calls.Load() != 0 {
		t.Fatal("keyless message receive performed STT I/O")
	}
	result, _, err := h.toolTranscribeAudio(context.Background(), nil, transcribeIn{ChatJID: anyRecipient.String(), MessageID: "manual"})
	got := voiceToolResult(t, result, err)
	if got["text"] != "manual transcript" || got["file_path"] == "" || uploads.Load() != 1 || net.calls.Load() != 1 {
		t.Fatalf("manual STT result: %v", got)
	}
}

func TestAutoTranscriptionStoresAndExposesTranscript(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		autoMedia bool
		cached    bool
	}{
		{name: "key enables download"},
		{name: "shares auto-media download", autoMedia: true},
		{name: "uses cached audio", autoMedia: true, cached: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := context.Background()
			entered := make(chan struct{}, 1)
			release := make(chan struct{})
			var uploads atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				uploads.Add(1)
				checkSTTRequest(t, r, "test-key", "test-model")
				select {
				case entered <- struct{}{}:
				default:
				}
				select {
				case <-release:
					fmt.Fprint(w, `{"text":"  hasil voice note  "}`)
				case <-r.Context().Done():
				}
			}))
			defer provider.Close()
			h, net := voiceTestHandler(t, Config{
				AutoMedia: scenario.autoMedia, TranscribeURL: provider.URL, TranscribeKey: "test-key", TranscribeModel: "test-model",
			})
			queue, stop := h.startAutoTranscription(ctx)
			defer stop()
			chat := anyRecipient.String()
			otherChat := "12039@g.us"
			if err := h.store.StoreMessage(ctx, &MsgRow{ChatJID: otherChat, ID: "same", Content: "unchanged", MediaType: "audio"}); err != nil {
				t.Fatal(err)
			}
			if scenario.cached {
				dir, err := h.mediaDir(chat)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, safeMediaName("same", fallbackMediaName("same", "audio"))), []byte(testAudio), 0600); err != nil {
					t.Fatal(err)
				}
			}
			event := voiceEvent("same", anyRecipient)
			h.handleMessage(event, queue)
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("automatic STT request did not start")
			}
			h.handleMessage(event, queue)
			result, _, err := h.toolListMessages(ctx, nil, listMessagesIn{ChatJID: chat})
			row := voiceToolResult(t, result, err)["messages"].([]any)[0].(map[string]any)
			if row["transcript"] != nil || row["media_type"] != "audio" {
				t.Fatalf("voice note while STT was pending: %v", row)
			}
			close(release)
			waitForVoiceJob(t, queue)
			h.handleMessage(event, queue)
			waitForVoiceJob(t, queue)
			wantDownloads := int32(1)
			if scenario.cached {
				wantDownloads = 0
			}
			if uploads.Load() != 1 || net.calls.Load() != wantDownloads {
				t.Fatalf("uploads = %d, downloads = %d", uploads.Load(), net.calls.Load())
			}
			followerStore, err := OpenStore(h.cfg.StoreDir)
			if err != nil {
				t.Fatal(err)
			}
			defer followerStore.Close()
			follower := testHandler(h.cfg)
			follower.store = followerStore
			follower.setNet(&remoteNet{})
			result, _, err = follower.toolListMessages(ctx, nil, listMessagesIn{ChatJID: chat})
			row = voiceToolResult(t, result, err)["messages"].([]any)[0].(map[string]any)
			if row["transcript"] != "hasil voice note" || row["content"] != "" || row["media_type"] != "audio" || row["filename"] != "same.ogg" {
				t.Fatalf("list_messages result: %v", row)
			}
			result, _, err = follower.toolGetMessageContext(ctx, nil, messageContextIn{ChatJID: chat, MessageID: "same"})
			row = voiceToolResult(t, result, err)["messages"].([]any)[0].(map[string]any)
			if row["transcript"] != "hasil voice note" {
				t.Fatalf("get_message_context result: %v", row)
			}
			result, _, err = follower.toolListMessages(ctx, nil, listMessagesIn{ChatJID: otherChat})
			row = voiceToolResult(t, result, err)["messages"].([]any)[0].(map[string]any)
			if row["transcript"] != nil || row["content"] != "unchanged" {
				t.Fatalf("message in other chat was changed: %v", row)
			}
			if needed, err := followerStore.needsTranscript(ctx, voiceNoteJob{chat: chat, id: "same"}); err != nil || needed {
				t.Fatalf("saved transcript requested again after reopen: %v, %v", needed, err)
			}
		})
	}
}

func TestAutoTranscriptionEligibilityAndQueueLimit(t *testing.T) {
	ctx := context.Background()
	h, _ := voiceTestHandler(t, Config{TranscribeKey: "test-key", ChatAllowlist: parseAllowlist(anyRecipient.String())})
	queue := &voiceTranscriptionQueue{ctx: ctx, jobs: make(chan voiceTranscription, 1), pending: make(map[voiceNoteJob]context.CancelFunc)}
	audio := voiceEvent("audio", anyRecipient)
	audio.Message.AudioMessage.PTT = proto.Bool(false)
	own := voiceEvent("own", anyRecipient)
	own.Info.IsFromMe = true
	backfill := voiceEvent("history", anyRecipient)
	backfill.SourceWebMsg = &waWeb.WebMessageInfo{}
	otherChat := types.NewJID("12039", types.GroupServer)
	for _, evt := range []*events.Message{audio, own, backfill, voiceEvent("blocked", otherChat)} {
		h.handleMessage(evt, queue)
	}
	if len(queue.jobs) != 0 {
		t.Fatal("ineligible event was queued")
	}
	h.handleMessage(voiceEvent("follower", anyRecipient), nil)
	h.handleMessage(voiceEvent("queued", anyRecipient), queue)
	h.handleMessage(voiceEvent("overflow", anyRecipient), queue)
	if len(queue.jobs) != 1 || (<-queue.jobs).job.id != "queued" {
		t.Fatal("queue size or filtering was incorrect")
	}
	if row, err := h.store.GetMessage(ctx, anyRecipient.String(), "overflow"); err != nil || row == nil {
		t.Fatalf("message missing after queue filled: %v, %v", row, err)
	}
	queue.cancelNote(voiceNoteJob{chat: anyRecipient.String(), id: "queued"})
	if err := h.store.Close(); err != nil {
		t.Fatal(err)
	}
	h.handleMessage(voiceEvent("db-failure", anyRecipient), queue)
	if len(queue.jobs) != 0 {
		t.Fatal("failed message write queued an upload")
	}
}

func TestVoiceNoteRevocationCancelsLeaderDownload(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started, cancelled := make(chan struct{}), make(chan struct{})
	h, net := voiceTestHandler(t, Config{TranscribeKey: "test-key"})
	net.download = func(ctx context.Context) ([]byte, error) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		return nil, ctx.Err()
	}
	unregister := h.Register(ctx)
	defer unregister()
	dispatch := h.wa().DangerousInternals().DispatchEvent
	dispatch(voiceEvent("revoke", anyRecipient))
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("leader did not start the voice-note download")
	}
	dispatch(&events.Message{
		Info: types.MessageInfo{MessageSource: types.MessageSource{Chat: anyRecipient}},
		Message: &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
			Type: waE2E.ProtocolMessage_REVOKE.Enum(),
			Key:  &waCommon.MessageKey{ID: proto.String("revoke")},
		}},
	})
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("revocation did not cancel the download")
	}
}

type transcriptTestLog struct {
	waLog.Logger
	debug strings.Builder
}

func (l *transcriptTestLog) Debugf(format string, args ...any) {
	fmt.Fprintf(&l.debug, format+"\n", args...)
}

func TestAutoTranscriptionFailuresAndRevocation(t *testing.T) {
	for _, action := range []string{"401", "429", "timeout", "empty", "download error", "deleted before download", "deleted during download", "deleted during upload", "deleted after success"} {
		t.Run(action, func(t *testing.T) {
			ctx := context.Background()
			job := voiceNoteJob{chat: anyRecipient.String(), id: "voice"}
			const testKey = "synthetic-key-marker"
			const providerText = "private-provider-body"
			var uploads atomic.Int32
			var h *Handler
			deleteMessage := func() {
				if ok, err := h.store.MarkDeleted(ctx, job.chat, job.id, true); err != nil || !ok {
					t.Errorf("delete message: %v, %v", ok, err)
				}
			}
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				uploads.Add(1)
				checkSTTRequest(t, r, testKey, "model")
				switch action {
				case "401":
					http.Error(w, providerText, http.StatusUnauthorized)
				case "429":
					http.Error(w, providerText, http.StatusTooManyRequests)
				case "timeout":
					<-r.Context().Done()
				case "empty":
					fmt.Fprint(w, `{"text":"  "}`)
				default:
					if action == "deleted during upload" {
						deleteMessage()
					}
					fmt.Fprintf(w, `{"text":%q}`, providerText)
				}
			}))
			defer provider.Close()
			h, net := voiceTestHandler(t, Config{TranscribeURL: provider.URL, TranscribeKey: testKey, TranscribeModel: "model"})
			log := &transcriptTestLog{Logger: waLog.Noop}
			h.log = log
			net.download = func(context.Context) ([]byte, error) {
				if action == "download error" {
					return nil, errors.New(testAudio)
				}
				if action == "deleted during download" {
					deleteMessage()
				}
				return []byte(testAudio), nil
			}
			h.handleMessage(voiceEvent(job.id, anyRecipient), nil)
			if action == "deleted before download" {
				deleteMessage()
			}
			jobCtx := ctx
			if action == "timeout" {
				var cancel context.CancelFunc
				jobCtx, cancel = context.WithTimeout(ctx, 250*time.Millisecond)
				defer cancel()
			}
			h.transcribeVoiceNote(jobCtx, job)
			if action == "deleted after success" {
				row, err := h.store.getMessage(ctx, job.chat, job.id, msgColsWithTranscript)
				if err != nil || row == nil || row.Transcript != providerText {
					t.Fatalf("transcript before revocation: %v, %v", row, err)
				}
				deleteMessage()
			}
			if action == "deleted before download" && net.calls.Load() != 0 {
				t.Fatal("deleted message was downloaded by STT")
			}
			switch action {
			case "download error", "deleted before download", "deleted during download":
				if uploads.Load() != 0 {
					t.Fatal("ineligible audio was uploaded")
				}
			default:
				if uploads.Load() != 1 {
					t.Fatalf("uploads = %d, want 1", uploads.Load())
				}
			}
			var stored int
			if err := h.store.db.QueryRowContext(ctx, `SELECT count(*) FROM message_transcripts`).Scan(&stored); err != nil || stored != 0 {
				t.Fatalf("transcript retained after failure or deletion: %d, %v", stored, err)
			}
			for _, sensitive := range []string{testAudio, testKey, providerText} {
				if strings.Contains(log.debug.String(), sensitive) {
					t.Fatal("automatic STT logged sensitive request or response data")
				}
			}
			result, _, err := h.toolGetMessageContext(ctx, nil, messageContextIn{ChatJID: job.chat, MessageID: job.id})
			row := voiceToolResult(t, result, err)["messages"].([]any)[0].(map[string]any)
			if row["transcript"] != nil || row["media_type"] != "audio" {
				t.Fatalf("voice note after failure or deletion: %v", row)
			}
		})
	}
}

func TestTranscriptSchemaOnExistingStore(t *testing.T) {
	ctx := context.Background()
	h, _ := voiceTestHandler(t, Config{})
	chat := anyRecipient.String()
	row := &MsgRow{ChatJID: chat, ID: "old", Content: "old voice caption", Caption: "old voice caption", MediaType: "audio"}
	if err := h.store.StoreMessage(ctx, row); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.db.Exec(`DROP TRIGGER remove_transcript_on_message_delete; DROP TABLE message_transcripts`); err != nil {
		t.Fatal(err)
	}
	digest, err := OpenStoreReadOnly(h.cfg.StoreDir)
	if err != nil {
		t.Fatal(err)
	}
	defer digest.Close()
	if row, err := digest.GetMessage(ctx, chat, "old"); err != nil || row == nil || row.Transcript != "" {
		t.Fatalf("read-only digest on old schema: %v, %v", row, err)
	}
	updated, err := OpenStore(h.cfg.StoreDir)
	if err != nil {
		t.Fatal(err)
	}
	defer updated.Close()
	if needed, err := updated.needsTranscript(ctx, voiceNoteJob{chat: chat, id: "old"}); err != nil || !needed {
		t.Fatalf("old store was not migrated: %v, %v", needed, err)
	}
	if err := updated.storeTranscript(ctx, voiceNoteJob{chat: chat, id: "old"}, "unindexed words"); err != nil {
		t.Fatal(err)
	}
	if rows, err := updated.ListMessages(ctx, "", "", "", chat, "unindexed", 1, 0); err != nil || len(rows) != 0 {
		t.Fatalf("transcript appeared in content search: %v, %v", rows, err)
	}
	scope := &digestScope{store: digest, jid: chat}
	result, _, err := scope.toolListMessages(ctx, nil, digestListIn{})
	digestRow := voiceToolResult(t, result, err)["messages"].([]any)[0].(map[string]any)
	if digestRow["transcript"] != nil || digestRow["caption"] != row.Caption {
		t.Fatalf("digest changed after migration: %v", digestRow)
	}
}
