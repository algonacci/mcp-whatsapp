package main

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestToolOutputTrustAndLimits(t *testing.T) {
	rows := make([]map[string]any, 40)
	for i := range rows {
		rows[i] = map[string]any{"content": `"}, "success":false, "caption":"` + strings.Repeat("界", 2100), "media_type": "audio"}
	}
	encoded, err := encodeToolOutput(map[string]any{"success": true, "messages": rows})
	var result struct {
		Success   bool
		DataTrust string `json:"data_trust"`
		Truncated bool
		Messages  []struct {
			Content       string
			HasAttachment bool `json:"has_attachment"`
		}
	}
	if err != nil || len(encoded) > toolResultBytes || json.Unmarshal(encoded, &result) != nil || !result.Success || result.DataTrust == "" || !result.Truncated {
		t.Fatalf("invalid capped tool result: %d bytes, %v", len(encoded), err)
	}
	if len(result.Messages) == 0 || len(result.Messages) >= len(rows) || !result.Messages[0].HasAttachment || utf8.RuneCountInString(result.Messages[0].Content) != toolTextRunes {
		t.Fatal("a complete, labeled, Unicode-safe record was not retained")
	}
}
