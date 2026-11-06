package main

import (
	"bytes"
	"encoding/json"
	"strings"
)

// Mistral's chat-completions API returns assistant content as a list of
// chunks when the model reasons:
//
//	"content": [
//	  {"type": "thinking", "thinking": [{"type": "text", "text": "..."}], "closed": true},
//	  {"type": "text", "text": "391"}
//	]
//
// Streams carry the same list in delta.content (first thinking-only lists,
// then one transition list holding the last thinking piece and the first text
// piece, then plain strings). OpenAI-style clients and CLIProxyAPI's own
// translators expect content to be a string, with reasoning as a separate
// reasoning_content string (the DeepSeek convention). normalizePayload
// rewrites the former into the latter and leaves everything else alone.

// mayNeedChange is a cheap byte scan that rules out payloads this plugin
// would never touch, before any JSON decoding.
func mayNeedChange(body []byte, stripResponseError bool) bool {
	if stripResponseError && bytes.Contains(body, []byte(`"response_error"`)) {
		return true
	}
	key := []byte(`"content"`)
	rest := body
	for {
		i := bytes.Index(rest, key)
		if i < 0 {
			return false
		}
		rest = rest[i+len(key):]
		j := skipSpace(rest, 0)
		if j < len(rest) && rest[j] == ':' {
			j = skipSpace(rest, j+1)
			if j < len(rest) && rest[j] == '[' {
				return true
			}
		}
	}
}

func skipSpace(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	return i
}

// normalizePayload rewrites one upstream payload: a whole non-streaming
// response, or one stream line with or without its "data: " prefix. It
// returns changed=false (and the input) when nothing needed rewriting.
func normalizePayload(body []byte, stripResponseError bool) ([]byte, bool) {
	prefix, doc := splitSSE(body)
	if len(doc) == 0 || doc[0] != '{' {
		return body, false
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(doc, &top) != nil {
		return body, false
	}
	rawChoices, ok := top["choices"]
	if !ok {
		return body, false
	}
	var choices []json.RawMessage
	if json.Unmarshal(rawChoices, &choices) != nil {
		return body, false
	}
	changed := false
	for i, rawChoice := range choices {
		var choice map[string]json.RawMessage
		if json.Unmarshal(rawChoice, &choice) != nil || choice == nil {
			continue
		}
		choiceChanged := false
		for _, key := range []string{"message", "delta"} {
			rawMsg, ok := choice[key]
			if !ok {
				continue
			}
			var msg map[string]json.RawMessage
			if json.Unmarshal(rawMsg, &msg) != nil || msg == nil {
				continue
			}
			if normalizeMessage(msg, key == "delta") {
				enc, err := marshalNoEscape(msg)
				if err != nil {
					return body, false
				}
				choice[key] = enc
				choiceChanged = true
			}
		}
		if stripResponseError {
			if _, ok := choice["response_error"]; ok {
				delete(choice, "response_error")
				choiceChanged = true
			}
		}
		if choiceChanged {
			enc, err := marshalNoEscape(choice)
			if err != nil {
				return body, false
			}
			choices[i] = enc
			changed = true
		}
	}
	if !changed {
		return body, false
	}
	encChoices, err := marshalNoEscape(choices)
	if err != nil {
		return body, false
	}
	top["choices"] = encChoices
	encTop, err := marshalNoEscape(top)
	if err != nil {
		return body, false
	}
	out := make([]byte, 0, len(prefix)+len(encTop))
	out = append(out, prefix...)
	out = append(out, encTop...)
	return out, true
}

// splitSSE separates a "data:" prefix from the JSON document that follows.
func splitSSE(body []byte) (prefix, doc []byte) {
	trimmed := bytes.TrimSpace(body)
	if rest, ok := bytes.CutPrefix(trimmed, []byte("data:")); ok {
		return []byte("data: "), bytes.TrimSpace(rest)
	}
	return nil, trimmed
}

// normalizeMessage rewrites a message or delta in place. It returns false and
// leaves the map untouched when content is not a list of thinking/text chunks.
func normalizeMessage(msg map[string]json.RawMessage, delta bool) bool {
	rawContent, ok := msg["content"]
	if !ok {
		return false
	}
	trimmed := bytes.TrimSpace(rawContent)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return false
	}
	var chunks []map[string]json.RawMessage
	if json.Unmarshal(trimmed, &chunks) != nil {
		return false
	}
	var text, thinking strings.Builder
	for _, chunk := range chunks {
		var typ string
		if json.Unmarshal(chunk["type"], &typ) != nil {
			return false
		}
		switch typ {
		case "text":
			var s string
			if json.Unmarshal(chunk["text"], &s) != nil {
				return false
			}
			text.WriteString(s)
		case "thinking":
			s, ok := thinkingText(chunk["thinking"])
			if !ok {
				return false
			}
			thinking.WriteString(s)
		default:
			// Unknown chunk kinds (images, references, ...) are not ours to
			// flatten; keep the original content so nothing is lost.
			return false
		}
	}

	if thinking.Len() > 0 {
		reasoning := ""
		if prev, ok := msg["reasoning_content"]; ok {
			_ = json.Unmarshal(prev, &reasoning) // non-string previous value is replaced
		}
		enc, err := marshalNoEscape(reasoning + thinking.String())
		if err != nil {
			return false
		}
		msg["reasoning_content"] = enc
	}

	switch {
	case text.Len() > 0:
		enc, err := marshalNoEscape(text.String())
		if err != nil {
			return false
		}
		msg["content"] = enc
	case delta:
		// A thinking-only delta carries no answer text; dropping content
		// matches DeepSeek-style reasoning deltas and avoids empty text blocks.
		delete(msg, "content")
	case hasToolCalls(msg):
		msg["content"] = json.RawMessage("null")
	default:
		msg["content"] = json.RawMessage(`""`)
	}
	return true
}

// thinkingText flattens a thinking chunk's payload, which is a list of text
// chunks (or, defensively, a plain string).
func thinkingText(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", true
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) != nil {
			return "", false
		}
		return s, true
	}
	var parts []map[string]json.RawMessage
	if json.Unmarshal(trimmed, &parts) != nil {
		return "", false
	}
	var b strings.Builder
	for _, part := range parts {
		raw, ok := part["text"]
		if !ok {
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return "", false
		}
		b.WriteString(s)
	}
	return b.String(), true
}

func hasToolCalls(msg map[string]json.RawMessage) bool {
	raw, ok := msg["tool_calls"]
	if !ok {
		return false
	}
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) && !bytes.Equal(trimmed, []byte("[]"))
}

// marshalNoEscape encodes v without HTML escaping (<, >, & stay literal, as
// upstream sent them) and without the encoder's trailing newline.
func marshalNoEscape(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return json.RawMessage(bytes.TrimRight(buf.Bytes(), "\n")), nil
}
