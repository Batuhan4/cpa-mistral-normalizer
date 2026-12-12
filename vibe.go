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
