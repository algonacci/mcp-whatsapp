package main

import (
	"context"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// parseRecipient converts a phone number or JID string into a JID.
func parseRecipient(recipient string) (types.JID, error) {
	s := strings.TrimSpace(recipient)
	s = strings.ReplaceAll(s, "+", "")
	s = strings.ReplaceAll(s, " ", "")
	if strings.Contains(s, "@") {
		return types.ParseJID(s)
	}
	if s == "" || !regexp.MustCompile(`^\d+$`).MatchString(s) {
		return types.EmptyJID, fmt.Errorf("recipient must be a phone number (country code, no +) or a JID")
	}
	return types.JID{User: s, Server: types.DefaultUserServer}, nil
}

// sendText sends a text message, optionally quoting a stored message and/or
// mentioning JIDs, and stores the outgoing row (own sends do not generate
// receive events).
func (h *Handler) sendText(ctx context.Context, to types.JID, text string, replyTo *MsgRow, mentions []string) (*MsgRow, error) {
	mentioned := make([]string, 0, len(mentions))
	for _, m := range mentions {
		if j, err := parseRecipient(m); err == nil && j.User != "" {
			mentioned = append(mentioned, j.ToNonAD().String())
		}
	}

	msg := &waE2E.Message{}
	if replyTo != nil || len(mentioned) > 0 {
		ci := replyContext(replyTo)
		if ci == nil {
			ci = &waE2E.ContextInfo{}
		}
		ci.MentionedJID = mentioned
		msg.ExtendedTextMessage = &waE2E.ExtendedTextMessage{Text: proto.String(text), ContextInfo: ci}
	} else {
		msg.Conversation = proto.String(text)
	}

	resp, err := h.net().SendMessage(ctx, to, msg)
	if err != nil {
		return nil, err
	}
	return h.storeOutgoing(resp, text, "text", "", "", quotedIDOf(replyTo))
}

func truncateRunes(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > n {
		return string(r[:n])
	}
	return string(r)
}

func quotedIDOf(m *MsgRow) string {
	if m == nil {
		return ""
	}
	return m.ID
}

func replyContext(reply *MsgRow) *waE2E.ContextInfo {
	if reply == nil {
		return nil
	}
	return &waE2E.ContextInfo{
		StanzaID:      proto.String(reply.ID),
		Participant:   proto.String(reply.Sender),
		QuotedMessage: &waE2E.Message{Conversation: proto.String(truncateRunes(reply.Content, 500))},
	}
}

// sendFile uploads and sends an image, video, audio or document. Documents
// always carry their real MIME type and file name (otherwise WhatsApp shows
// them as unnamed .bin files).
func (h *Handler) sendFile(ctx context.Context, to types.JID, path, caption string, reply *MsgRow) (*MsgRow, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read media file: %v", err)
	}

	mediaType, mimeType := classifyMedia(path, data)
	base := filepath.Base(path)
	msg := &waE2E.Message{}
	quote := replyContext(reply)

	resp, err := h.net().Upload(withRecipient(ctx, to), data, mediaType)
	if err != nil {
		return nil, fmt.Errorf("upload failed: %v", err)
	}

	switch mediaType {
	case whatsmeow.MediaImage:
		msg.ImageMessage = &waE2E.ImageMessage{
			ContextInfo:   quote,
			Caption:       proto.String(caption),
			Mimetype:      proto.String(mimeType),
			URL:           &resp.URL,
			DirectPath:    &resp.DirectPath,
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    &resp.FileLength,
		}
	case whatsmeow.MediaVideo:
		msg.VideoMessage = &waE2E.VideoMessage{
			ContextInfo:   quote,
			Caption:       proto.String(caption),
			Mimetype:      proto.String(mimeType),
			URL:           &resp.URL,
			DirectPath:    &resp.DirectPath,
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    &resp.FileLength,
		}
	case whatsmeow.MediaAudio:
		msg.AudioMessage = &waE2E.AudioMessage{
			ContextInfo:   quote,
			Mimetype:      proto.String(mimeType),
			URL:           &resp.URL,
			DirectPath:    &resp.DirectPath,
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    &resp.FileLength,
		}
	default:
		msg.DocumentMessage = &waE2E.DocumentMessage{
			ContextInfo:   quote,
			Title:         proto.String(base),
			FileName:      proto.String(base),
			Caption:       proto.String(caption),
			Mimetype:      proto.String(mimeType),
			URL:           &resp.URL,
			DirectPath:    &resp.DirectPath,
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    &resp.FileLength,
		}
	}

	sendResp, err := h.net().SendMessage(ctx, to, msg)
	if err != nil {
		return nil, err
	}
	storeType := "file"
	switch mediaType {
	case whatsmeow.MediaImage:
		storeType = "image"
	case whatsmeow.MediaVideo:
		storeType = "video"
	case whatsmeow.MediaAudio:
		storeType = "audio"
	}
	return h.storeOutgoing(sendResp, caption, storeType, storeType, base, quotedIDOf(reply))
}

// sendVoiceNote sends any audio file as a playable WhatsApp voice note (PTT).
// Non-Opus input is converted via ffmpeg; the temp file is removed afterwards.
func (h *Handler) sendVoiceNote(ctx context.Context, to types.JID, path string, reply *MsgRow) (*MsgRow, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read audio file: %v", err)
	}

	cleanPath := path
	converted := false
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))
	isOpusOgg := (ext == "ogg" || ext == "opus") && len(data) > 4 && string(data[0:4]) == "OggS"
	if !isOpusOgg {
		convertedPath, err := convertToOpusOGG(path)
		if err != nil {
			return nil, err
		}
		cleanPath = convertedPath
		converted = true
		defer func() {
			if converted {
				os.Remove(convertedPath) // do not leave converted copies behind
			}
		}()
		data, err = os.ReadFile(cleanPath)
		if err != nil {
			return nil, fmt.Errorf("cannot read converted audio: %v", err)
		}
	}

	seconds, waveform, err := analyzeOggOpus(data)
	if err != nil {
		return nil, err
	}

	resp, err := h.net().Upload(withRecipient(ctx, to), data, whatsmeow.MediaAudio)
	if err != nil {
		return nil, fmt.Errorf("upload failed: %v", err)
	}

	msg := &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
		ContextInfo:   replyContext(reply),
		Mimetype:      proto.String("audio/ogg; codecs=opus"),
		URL:           &resp.URL,
		DirectPath:    &resp.DirectPath,
		MediaKey:      resp.MediaKey,
		FileEncSHA256: resp.FileEncSHA256,
		FileSHA256:    resp.FileSHA256,
		FileLength:    &resp.FileLength,
		Seconds:       proto.Uint32(seconds),
		PTT:           proto.Bool(true),
		Waveform:      waveform,
	}}
	sendResp, err := h.net().SendMessage(ctx, to, msg)
	if err != nil {
		return nil, err
	}
	return h.storeOutgoing(sendResp, "", "audio", "audio", filepath.Base(cleanPath), quotedIDOf(reply))
}

// storeOutgoing records a message sent by this client (whatsmeow does not emit
// receive events for its own sends) and writes an audit line to stderr.
func (h *Handler) storeOutgoing(resp whatsmeow.SendResponse, content, msgType, mediaType, filename, quotedID string) (*MsgRow, error) {
	row := &MsgRow{
		ID:          resp.ID,
		ChatJID:     resp.Chat.String(),
		Sender:      h.ownJID().String(),
		Content:     content,
		Timestamp:   resp.Timestamp.Unix(),
		IsFromMe:    true,
		MessageType: msgType,
		MediaType:   mediaType,
		Filename:    filename,
		QuotedID:    quotedID,
	}
	if content == "" && mediaType == "" {
		row.MessageType = "text"
	}
	if err := h.store.StoreMessage(context.Background(), row); err != nil {
		return row, fmt.Errorf("sent but failed to record locally: %v", err)
	}
	h.store.UpsertChat(context.Background(), row.ChatJID, "", row.Timestamp)
	h.log.Infof("[audit] sent %s to %s (id %s)", msgType, row.ChatJID, row.ID)
	return row, nil
}

// editMessage edits a previously sent text message.
func (h *Handler) editMessage(ctx context.Context, chatJID, msgID, newText string) error {
	to, err := types.ParseJID(chatJID)
	if err != nil {
		return fmt.Errorf("invalid chat JID: %v", err)
	}
	edited := &waE2E.Message{Conversation: proto.String(newText)}
	_, err = h.net().SendMessage(ctx, to, h.wa().BuildEdit(to, msgID, edited))
	if err == nil {
		h.log.Infof("[audit] edited %s in %s", msgID, chatJID)
		h.store.ApplyEdit(ctx, chatJID, msgID, newText, timeNow())
	}
	return err
}

// deleteMessage revokes a message: for own messages, or for others' messages
// when admin of the chat.
func (h *Handler) deleteMessage(ctx context.Context, chatJID, msgID string, forMe bool) error {
	to, err := types.ParseJID(chatJID)
	if err != nil {
		return fmt.Errorf("invalid chat JID: %v", err)
	}
	sender := types.EmptyJID
	if !forMe {
		msg, err := h.store.GetMessage(ctx, chatJID, msgID)
		if err != nil || msg == nil {
			return fmt.Errorf("message not found locally")
		}
		sender, err = types.ParseJID(msg.Sender)
		if err != nil {
			return fmt.Errorf("cannot resolve sender for revoke: %v", err)
		}
	}
	_, err = h.net().SendMessage(ctx, to, h.wa().BuildRevoke(to, sender, msgID))
	if err == nil {
		h.log.Infof("[audit] revoked %s in %s (for_me=%v)", msgID, chatJID, forMe)
		h.store.MarkDeleted(ctx, chatJID, msgID, forMe)
	}
	return err
}

// downloadMedia downloads the attachment of a stored message to a per-message
// path under <store>/media/<chat>/ and returns the absolute path.
func (h *Handler) downloadMedia(ctx context.Context, chatJID, msgID string) (string, string, string, error) {
	msg, err := h.store.GetMediaInfo(ctx, chatJID, msgID)
	if err != nil {
		return "", "", "", fmt.Errorf("failed to look up message: %v", err)
	}
	if msg == nil || msg.Deleted {
		return "", "", "", fmt.Errorf("message not found")
	}
	if msg.MediaType == "" {
		return "", "", "", fmt.Errorf("message has no media")
	}

	mediaDir, err := h.mediaDir(chatJID)
	if err != nil {
		return "", "", "", err
	}
	name := safeMediaName(msgID, msg.Filename)
	localPath := filepath.Join(mediaDir, name)
	if abs, err := filepath.Abs(localPath); err == nil {
		localPath = abs
	}
	if _, err := os.Stat(localPath); err == nil {
		return localPath, msg.MediaType, name, nil
	}

	downloader, err := buildDownloader(msg)
	if err != nil {
		return "", "", "", err
	}
	data, err := h.net().Download(ctx, downloader)
	if err != nil {
		return "", "", "", fmt.Errorf("download failed: %v", err)
	}
	// A concurrent reader must see either the complete attachment or no file.
	tmp, err := os.CreateTemp(mediaDir, ".download-*")
	if err != nil {
		return "", "", "", fmt.Errorf("failed to write media file: %v", err)
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(data)
	closeErr := tmp.Close()
	if writeErr != nil {
		return "", "", "", fmt.Errorf("failed to write media file: %v", writeErr)
	}
	if closeErr != nil {
		return "", "", "", fmt.Errorf("failed to close media file: %v", closeErr)
	}
	if err := h.store.publishChatMedia(ctx, chatJID, msgID, func() error {
		if err := os.Rename(tmp.Name(), localPath); err != nil {
			if _, statErr := os.Stat(localPath); statErr != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return "", "", "", fmt.Errorf("failed to publish media file: %v", err)
	}
	return localPath, msg.MediaType, name, nil
}

// MediaDownloader adapts stored CDN metadata to whatsmeow.DownloadableMessage.
type MediaDownloader struct {
	ChatJID    string // lets the leader re-read the media keys from its own store
	MsgID      string
	URL        string
	DirectPath string
	MediaKey   []byte
	FileSHA256 []byte
	FileEncSHA []byte
	MediaType  whatsmeow.MediaType
}

func (d *MediaDownloader) GetDirectPath() string    { return d.DirectPath }
func (d *MediaDownloader) GetMediaKey() []byte      { return d.MediaKey }
func (d *MediaDownloader) GetFileSHA256() []byte    { return d.FileSHA256 }
func (d *MediaDownloader) GetFileEncSHA256() []byte { return d.FileEncSHA }

// extractDirectPath recovers the CDN path from a media URL when the stored
// direct_path is missing.
func extractDirectPath(url string) string {
	if i := strings.Index(url, ".net/"); i >= 0 {
		path := url[i+5:]
		if q := strings.IndexByte(path, '?'); q >= 0 {
			path = path[:q]
		}
		return "/" + path
	}
	return url
}

// classifyMedia picks the WhatsApp media category and MIME type from the file
// extension, falling back to content sniffing.
func classifyMedia(path string, data []byte) (whatsmeow.MediaType, string) {
	ext := strings.ToLower(filepath.Ext(path))
	mimeType := mime.TypeByExtension(ext)
	if mimeType == "" && len(data) > 0 {
		mimeType = http.DetectContentType(data[:minInt(len(data), 512)])
	}

	switch {
	case strings.HasPrefix(mimeType, "image/"):
		return whatsmeow.MediaImage, mimeType
	case strings.HasPrefix(mimeType, "video/"):
		return whatsmeow.MediaVideo, mimeType
	case strings.HasPrefix(mimeType, "audio/"):
		return whatsmeow.MediaAudio, mimeType
	}

	// Extension map for cases mime.TypeByExtension misses (e.g. .avi).
	switch ext {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".heic":
		return whatsmeow.MediaImage, orDefault(mimeType, "image/jpeg")
	case ".mp4", ".avi", ".mov", ".mkv", ".webm", ".3gp":
		return whatsmeow.MediaVideo, orDefault(mimeType, "video/mp4")
	case ".ogg", ".opus", ".mp3", ".m4a", ".wav", ".aac", ".flac", ".amr":
		return whatsmeow.MediaAudio, orDefault(mimeType, "audio/ogg; codecs=opus")
	}
	if mimeType == "application/octet-stream" || mimeType == "" {
		return whatsmeow.MediaDocument, "application/octet-stream"
	}
	return whatsmeow.MediaDocument, mimeType
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// mediaDir returns the private per-chat media directory.
func (h *Handler) mediaDir(chatJID string) (string, error) {
	dir := filepath.Join(h.cfg.StoreDir, "media", sanitizePathSegment(chatJID))
	if err := mkdirPrivate(dir); err != nil {
		return "", fmt.Errorf("failed to create media directory: %v", err)
	}
	return dir, nil
}

var unsafeChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// sanitizePathSegment strips anything that could escape the media directory.
func sanitizePathSegment(s string) string {
	s = strings.ReplaceAll(s, "@", "_at_")
	s = unsafeChars.ReplaceAllString(s, "_")
	s = strings.Trim(s, "._")
	if s == "" {
		return "unknown"
	}
	return s
}

// safeMediaName produces a per-message filename: never path-traversal, never a
// collision between two messages that shared the same original name.
func safeMediaName(msgID, filename string) string {
	base := filepath.Base(filename)
	if base == "" || base == "." || base == ".." || base == "/" || base == `\` {
		base = ""
	}
	base = unsafeChars.ReplaceAllString(base, "_")
	if base == "" {
		return sanitizePathSegment(msgID)
	}
	name := msgID + "_" + base
	if len(name) > 200 {
		name = name[:100] + "_" + base
	}
	return name
}

// timeNow returns the current unix time (seconds).
func timeNow() int64 {
	return time.Now().Unix()
}

// buildDownloader turns stored media metadata into a whatsmeow download.
func buildDownloader(msg *MsgRow) (*MediaDownloader, error) {
	if len(msg.MediaKey) == 0 || len(msg.FileSHA256) == 0 || len(msg.FileEncSHA) == 0 || msg.FileLength == 0 {
		return nil, fmt.Errorf("incomplete media metadata for download")
	}
	waType := map[string]whatsmeow.MediaType{
		"image":    whatsmeow.MediaImage,
		"video":    whatsmeow.MediaVideo,
		"audio":    whatsmeow.MediaAudio,
		"document": whatsmeow.MediaDocument,
	}[msg.MediaType]
	if waType == "" {
		return nil, fmt.Errorf("unsupported media type %q", msg.MediaType)
	}
	directPath := msg.DirectPath
	if directPath == "" {
		directPath = extractDirectPath(msg.URL)
	}
	return &MediaDownloader{
		ChatJID:    msg.ChatJID,
		MsgID:      msg.ID,
		URL:        msg.URL,
		DirectPath: directPath,
		MediaKey:   msg.MediaKey,
		FileSHA256: msg.FileSHA256,
		FileEncSHA: msg.FileEncSHA,
		MediaType:  waType,
	}, nil
}
