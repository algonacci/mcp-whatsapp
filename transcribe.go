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
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	transcriptionTimeout = 120 * time.Second
	voiceQueueSize       = 32
)

var transcriptionClient = &http.Client{Timeout: transcriptionTimeout}

type voiceNoteJob struct {
	chat string
	id   string
}

type voiceTranscription struct {
	job voiceNoteJob
	ctx context.Context
}

type voiceTranscriptionQueue struct {
	ctx  context.Context
	jobs chan voiceTranscription

	mu      sync.Mutex
	pending map[voiceNoteJob]context.CancelFunc
}

func (h *Handler) startAutoTranscription(ctx context.Context) (*voiceTranscriptionQueue, func()) {
	if h.cfg.TranscribeKey == "" {
		return nil, func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	queue := &voiceTranscriptionQueue{
		ctx:     ctx,
		jobs:    make(chan voiceTranscription, voiceQueueSize),
		pending: make(map[voiceNoteJob]context.CancelFunc),
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case work := <-queue.jobs:
				h.transcribeVoiceNote(work.ctx, work.job)
				queue.mu.Lock()
				queue.pending[work.job]()
				delete(queue.pending, work.job)
				queue.mu.Unlock()
			}
		}
	}()
	return queue, func() {
		cancel()
		<-done
	}
}

func (q *voiceTranscriptionQueue) enqueue(job voiceNoteJob) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, ok := q.pending[job]; ok {
		return true
	}
	if q.ctx.Err() != nil {
		return false
	}
	ctx, cancel := context.WithCancel(q.ctx)
	select {
	case q.jobs <- voiceTranscription{job: job, ctx: ctx}:
		q.pending[job] = cancel
		return true
	default:
		cancel()
		return false
	}
}

func (q *voiceTranscriptionQueue) cancelNote(job voiceNoteJob) {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if cancel := q.pending[job]; cancel != nil {
		cancel()
	}
}

func (h *Handler) transcribeVoiceNote(parent context.Context, job voiceNoteJob) {
	if parent.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, transcriptionTimeout)
	defer cancel()
	if !h.transcriptionNeeded(ctx, job) {
		return
	}
	path, _, _, err := h.downloadMedia(ctx, job.chat, job.id)
	if err != nil {
		h.log.Debugf("auto-transcribe: media download failed")
		return
	}
	// A revocation can arrive while the media download is in progress.
	if !h.transcriptionNeeded(ctx, job) {
		return
	}
	text, err := transcribeFile(ctx, h.cfg, path)
	if err != nil {
		h.log.Debugf("auto-transcribe: STT request failed")
		return
	}
	if text = strings.TrimSpace(text); text == "" {
		h.log.Debugf("auto-transcribe: empty transcript")
		return
	}
	if err := h.store.storeTranscript(ctx, job, text); err != nil {
		h.log.Debugf("auto-transcribe: transcript write failed")
	}
}

func (h *Handler) transcriptionNeeded(ctx context.Context, job voiceNoteJob) bool {
	needed, err := h.store.needsTranscript(ctx, job)
	if err != nil {
		h.log.Debugf("auto-transcribe: message lookup failed")
	}
	return needed && err == nil
}

// transcribeFile posts an audio file to the configured OpenAI-compatible STT endpoint.
func transcribeFile(ctx context.Context, cfg Config, path string) (string, error) {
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
	part, err := writer.CreateFormFile("file", filepath.Base(path))
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(part, f); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.TranscribeURL, &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if cfg.TranscribeKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.TranscribeKey)
	}

	resp, err := transcriptionClient.Do(req)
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
