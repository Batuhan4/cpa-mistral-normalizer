package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func callEnvelope(t *testing.T, p *Plugin, method string, req []byte) (envelope, bool) {
	t.Helper()
	out, ok := p.dispatch(method, req)
	var env envelope
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("%s: bad envelope %s", method, out)
	}
	return env, ok
}

func register(t *testing.T, p *Plugin, configYAML string) registration {
	t.Helper()
	env, ok := callEnvelope(t, p, methodPluginRegister, mustJSON(t, lifecycleRequest{ConfigYAML: []byte(configYAML), SchemaVersion: 9}))
	if !ok || !env.OK {
		t.Fatalf("register failed: %+v", env.Error)
	}
	var reg registration
	if err := json.Unmarshal(env.Result, &reg); err != nil {
		t.Fatal(err)
	}
	return reg
}

func normalizeVia(t *testing.T, p *Plugin, req transformRequest) []byte {
	t.Helper()
	wire := map[string]any{
		"FromFormat": req.FromFormat, "ToFormat": req.ToFormat, "Model": req.Model, "Stream": req.Stream,
		"Body": req.Body,
	}
	if req.TranslatedRequest != nil {
		wire["TranslatedRequest"] = []byte(req.TranslatedRequest)
	}
	env, ok := callEnvelope(t, p, methodNormalizeBefore, mustJSON(t, wire))
	if !ok || !env.OK {
		t.Fatalf("normalize failed: %+v", env.Error)
	}
	var resp struct{ Body []byte }
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatal(err)
	}
	return resp.Body
}

func TestRegistration(t *testing.T) {
	reg := register(t, newPlugin(), "enabled: true\npriority: 3\n")
	if reg.SchemaVersion != schemaVersion || !reg.Capabilities.ResponseBeforeTranslator {
		t.Fatalf("registration %+v", reg)
	}
	m := reg.Metadata
	if m.Name != pluginName || m.Version != pluginVersion || m.Author == "" || m.GitHubRepository == "" {
		t.Fatalf("metadata %+v", m)
	}
	// The host decodes capabilities by these exact JSON keys.
	raw := mustJSON(t, reg)
	if !strings.Contains(string(raw), `"capabilities":{"response_before_translator":true}`) {
		t.Fatalf("capability key: %s", raw)
	}
}

func TestParseSettings(t *testing.T) {
	cases := []struct {
		yaml   string
		models []string
		strip  bool
	}{
		{"", []string{"*"}, true},
		{"enabled: true\npriority: 1\n", []string{"*"}, true},
		{"models:\n    - deepseek-*\n    - glm-5\nstrip_response_error: false\n", []string{"deepseek-*", "glm-5"}, false},
		{"models: [a, b]\n", []string{"a", "b"}, true},
		{"models: 'a, b ,c'\n", []string{"a", "b", "c"}, true},
		{"models: []\n", []string{"*"}, true},
	}
	for _, c := range cases {
		s, err := parseSettings([]byte(c.yaml))
		if err != nil {
			t.Fatalf("%q: %v", c.yaml, err)
		}
		if strings.Join(s.models, "|") != strings.Join(c.models, "|") || s.stripResponseError != c.strip {
			t.Fatalf("%q: got %v %v", c.yaml, s.models, s.stripResponseError)
		}
	}
	for _, bad := range []string{"models: [1]\n", "models: {a: b}\n", "models: ['[']\n", "models: [\n"} {
		if _, err := parseSettings([]byte(bad)); err == nil {
			t.Fatalf("%q: want an error", bad)
		}
	}
}

func TestBadConfigKeepsPreviousSettings(t *testing.T) {
	p := newPlugin()
	register(t, p, "models: [keep-me]\n")
	env, ok := callEnvelope(t, p, methodPluginReconfigure, mustJSON(t, lifecycleRequest{ConfigYAML: []byte("models: [1]\n")}))
	if ok || env.OK || env.Error == nil {
		t.Fatal("bad config must fail")
	}
	if got := p.cfg.Load().models; len(got) != 1 || got[0] != "keep-me" {
		t.Fatalf("settings changed to %v", got)
	}
}

func TestModelMatching(t *testing.T) {
	s, err := parseSettings([]byte("models: [deepseek-v4-1-flash-1017, 'zai-glm-*']\n"))
	if err != nil {
		t.Fatal(err)
	}
	for model, want := range map[string]bool{
		"deepseek-v4-1-flash-1017":       true,
		"DeepSeek-V4-1-Flash-1017":       true,
		"deepseek-v4-1-flash-1017(high)": true,
		"zai-glm-5-3-flash":              true,
		"deepseek-v4.1-flash":            false,
		"glm-5.3":                        false,
		"":                               false,
	} {
		if got := s.matchModel(model); got != want {
			t.Fatalf("%q: got %v want %v", model, got, want)
		}
	}
}

func TestNormalizeScoping(t *testing.T) {
	p := newPlugin()
	register(t, p, "models: [deepseek-v4-1-flash-1017, 'zai-glm-*']\n")
	body := []byte(streamTransition)

	if out := normalizeVia(t, p, transformRequest{FromFormat: "openai", ToFormat: "openai-response", Model: "deepseek-v4-1-flash-1017", Stream: true, Body: body}); len(out) == 0 {
		t.Fatal("matched model must be rewritten")
	}
	if out := normalizeVia(t, p, transformRequest{FromFormat: "openai", ToFormat: "openai", Model: "deepseek-v4.1-flash", Stream: true, Body: body}); len(out) != 0 {
		t.Fatal("other model must be left alone")
	}
	if out := normalizeVia(t, p, transformRequest{FromFormat: "claude", ToFormat: "openai", Model: "deepseek-v4-1-flash-1017", Body: body}); len(out) != 0 {
		t.Fatal("non-OpenAI upstream format must be left alone")
	}
	// The host's Model does not match, but the provider request body names a matched model.
	tr := json.RawMessage(`{"model":"zai-glm-5-3","messages":[]}`)
	if out := normalizeVia(t, p, transformRequest{FromFormat: "openai", ToFormat: "claude", Model: "alias", Body: body, TranslatedRequest: tr}); len(out) == 0 {
		t.Fatal("model from the translated request must match")
	}
	// Plain content: nothing to change, empty Body (host keeps its bytes).
	if out := normalizeVia(t, p, transformRequest{FromFormat: "openai", Model: "deepseek-v4-1-flash-1017", Stream: true, Body: []byte(streamPlainText)}); len(out) != 0 {
		t.Fatal("plain content must return an empty body")
	}
}

func TestDispatchErrors(t *testing.T) {
	p := newPlugin()
	if env, ok := callEnvelope(t, p, "nope", nil); ok || env.OK || env.Error.Code != codeUnknownMethod {
		t.Fatalf("unknown method: %+v", env)
	}
	if env, ok := callEnvelope(t, p, methodNormalizeBefore, []byte("{")); ok || env.OK {
		t.Fatalf("bad request: %+v", env)
	}
	for _, m := range []string{methodPluginQuiesce, methodPluginShutdown} {
		if env, ok := callEnvelope(t, p, m, nil); !ok || !env.OK {
			t.Fatalf("%s: %+v", m, env)
		}
	}
	if env, ok := callEnvelope(t, p, methodPluginRegister, nil); !ok || !env.OK {
		t.Fatalf("register without a body must use defaults: %+v", env)
	}
}

// hostTransformRequest has the host's field order and types (no JSON tags).
type hostTransformRequest struct {
	FromFormat        string
	ToFormat          string
	Model             string
	Stream            bool
	OriginalRequest   []byte
	TranslatedRequest []byte
	Body              []byte
}

func TestDecodeTransformRequest(t *testing.T) {
	cases := []hostTransformRequest{
		{FromFormat: "openai", ToFormat: "claude", Model: `we"ird,"OriginalRequest":x`, Stream: true,
			OriginalRequest: []byte(`{"a":1}`), TranslatedRequest: []byte(`{"model":"zai-glm-5-3"}`), Body: []byte(streamTransition)},
		{FromFormat: "openai", Model: "m"},
		{FromFormat: "openai", Model: "m", Body: []byte(`{"Body":"x","OriginalRequest":1}`)},
	}
	for _, c := range cases {
		raw := mustJSON(t, c)
		got, err := decodeTransformRequest(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got.FromFormat != c.FromFormat || got.ToFormat != c.ToFormat || got.Model != c.Model || got.Stream != c.Stream || string(got.Body) != string(c.Body) {
			t.Fatalf("fast path mismatch: %+v vs %+v", got, c)
		}
		if translatedModel(got.TranslatedRequest) != translatedModel(json.RawMessage(mustJSON(t, c.TranslatedRequest))) {
			t.Fatal("translated request mismatch")
		}
	}
	// Different field order (not what the host sends) still decodes via the fallback.
	got, err := decodeTransformRequest([]byte(`{"Body":"eyJhIjoxfQ==","Model":"m","FromFormat":"openai"}`))
	if err != nil || got.Model != "m" || string(got.Body) != `{"a":1}` {
		t.Fatalf("fallback: %+v %v", got, err)
	}
}
