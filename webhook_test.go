package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWebhookSignature(t *testing.T) {
	for _, secret := range []string{"", "webhook synthetic secret"} {
		name := "unsigned"
		if secret != "" {
			name = "signed"
		}
		t.Run(name, func(t *testing.T) {
			called := make(chan struct{}, 1)
			sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called <- struct{}{}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				var event map[string]any
				if err := json.Unmarshal(body, &event); err != nil || event["content"] != "Quotes \"&\" Unicode 🎧" || event["event"] != "message" {
					t.Errorf("unexpected webhook body %q: %v", body, err)
				}
				got := r.Header.Get("X-Webhook-Signature")
				want := ""
				if secret != "" {
					mac := hmac.New(sha256.New, []byte(secret))
					mac.Write(body)
					want = "sha256=" + hex.EncodeToString(mac.Sum(nil))
				}
				if got != want || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
					t.Errorf("unexpected webhook method or headers: %v", r.Header)
				}
			}))
			defer sink.Close()
			t.Setenv("MCP_WHATSAPP_WEBHOOK_URL", sink.URL)
			t.Setenv("MCP_WHATSAPP_WEBHOOK_SECRET", secret)
			testHandler(LoadConfig()).notifyWebhook(&MsgRow{ID: "signed-message", Content: "Quotes \"&\" Unicode 🎧"})
			if len(called) != 1 {
				t.Fatal("webhook was not delivered")
			}
		})
	}
}
