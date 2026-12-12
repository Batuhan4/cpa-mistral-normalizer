package main

import (
	"encoding/json"
	"strings"
)

func validVibeVersion(version string) bool {
	parts := strings.Split(version, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for _, c := range part {
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	return len(version) <= 32
}

// Only the selected upstream model is considered. A client alias is not
// evidence about which provider won credential selection on this attempt.
// The host ABI does not expose a reliable provider identity in this hook.
func (p *Plugin) interceptVibe(raw []byte) ([]byte, bool) {
	cfg := p.cfg.Load()
	if len(cfg.vibeModels) == 0 {
		return okEnvelope(struct{}{})
	}
	var req struct {
		ToFormat string
		Model    string
		Headers  map[string][]string
	}
	if json.Unmarshal(raw, &req) != nil {
		return errorEnvelope(codeBadRequest, "decode Vibe interceptor request"), false
	}
	if req.ToFormat != "openai" {
		return okEnvelope(struct{}{})
	}
	matched := false
	for _, model := range cfg.vibeModels {
		if strings.EqualFold(baseModelName(req.Model), strings.TrimSpace(model)) {
			matched = true
			break
		}
	}
	if !matched {
		return okEnvelope(struct{}{})
	}
	// Clear all spellings first: the wire map may contain noncanonical keys.
	var clear []string
	for name := range req.Headers {
		if strings.EqualFold(name, "User-Agent") {
			clear = append(clear, name)
		}
	}
	return okEnvelope(struct {
		Headers      map[string][]string
		ClearHeaders []string `json:",omitempty"`
	}{map[string][]string{"User-Agent": {cfg.vibeUserAgent}}, clear})
}

// Normalize after native translation so Messages and Responses clients get the
// same upstream metadata as chat-completions clients. Never replace a caller's
// explicit call_source or unrelated metadata.
func (p *Plugin) normalizeVibeRequest(raw []byte) ([]byte, bool) {
	var req struct {
		ToFormat string
		Model    string
		Body     []byte
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return errorEnvelope(codeBadRequest, "decode Vibe normalizer request"), false
	}
	cfg := p.cfg.Load()
	matched := false
	for _, model := range cfg.vibeModels {
		if strings.EqualFold(baseModelName(req.Model), strings.TrimSpace(model)) {
			matched = true
			break
		}
	}
	if req.ToFormat != "openai" || !matched {
		return okEnvelope(payloadResponse{})
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(req.Body, &body) != nil || body == nil {
		return errorEnvelope(codeBadRequest, "Vibe body must be an object"), false
	}
	var metadata map[string]json.RawMessage
	if value, exists := body["metadata"]; exists {
		if json.Unmarshal(value, &metadata) != nil {
			return errorEnvelope(codeBadRequest, "Vibe metadata must be an object"), false
		}
	}
	if metadata == nil {
		metadata = make(map[string]json.RawMessage)
	}
	if _, exists := metadata["call_source"]; exists {
		return okEnvelope(payloadResponse{})
	}
	metadata["call_source"] = json.RawMessage(`"vibe_code"`)
	encoded, err := marshalNoEscape(metadata)
	if err != nil {
		return errorEnvelope(codeInternal, "encode Vibe metadata"), false
	}
	body["metadata"] = encoded
	encoded, err = marshalNoEscape(body)
	if err != nil {
		return errorEnvelope(codeInternal, "encode Vibe body"), false
	}
	return okEnvelope(payloadResponse{Body: encoded})
}
