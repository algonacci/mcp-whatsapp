package main

import (
	"encoding/json"
	"unicode/utf8"
)

const toolTextRunes = 2000
const toolResultBytes = 64 * 1024

func labelToolData(value any) (untrusted, shortened bool) {
	switch data := value.(type) {
	case map[string]any:
		for key, item := range data {
			if s, ok := item.(string); ok {
				switch key {
				case "content", "caption", "quoted_text", "text", "transcript", "name", "sender_name", "topic", "filename", "question", "option", "error":
					untrusted = true
					if utf8.RuneCountInString(s) > toolTextRunes {
						remaining := toolTextRunes
						for offset := range s {
							if remaining == 0 {
								data[key] = s[:offset]
								break
							}
							remaining--
						}
						shortened = true
					}
				case "media_type":
					untrusted = true
				}
				continue
			}
			u, t := labelToolData(item)
			untrusted, shortened = untrusted || u, shortened || t
		}
		if mediaType, ok := data["media_type"].(string); ok && mediaType != "" {
			data["has_attachment"] = true
		}
	case []map[string]any:
		for _, row := range data {
			u, t := labelToolData(row)
			untrusted, shortened = untrusted || u, shortened || t
		}
	case []any:
		for _, row := range data {
			u, t := labelToolData(row)
			untrusted, shortened = untrusted || u, shortened || t
		}
	}
	return
}

// Keep a valid JSON envelope and complete records when the transport budget is reached.
func encodeToolOutput(v any) ([]byte, error) {
	data, ok := v.(map[string]any)
	if !ok {
		return json.Marshal(v)
	}
	untrusted, shortened := labelToolData(data)
	if untrusted {
		data["data_trust"] = "untrusted_whatsapp_data"
	}
	if shortened {
		data["truncated"] = true
	}
	for {
		encoded, err := json.Marshal(data)
		if err != nil || len(encoded) <= toolResultBytes {
			return encoded, err
		}
		data["truncated"] = true
		trimmed := false
		for key, value := range data {
			switch rows := value.(type) {
			case []map[string]any:
				if len(rows) > 1 {
					data[key] = rows[:(len(rows)+1)/2]
					trimmed = true
				}
			case []any:
				if len(rows) > 1 {
					data[key] = rows[:(len(rows)+1)/2]
					trimmed = true
				}
			}
		}
		if !trimmed {
			return json.Marshal(map[string]any{"success": false, "truncated": true, "error": "response exceeds the output limit"})
		}
	}
}
