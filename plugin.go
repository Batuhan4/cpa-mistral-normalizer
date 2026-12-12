package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"sync/atomic"

	"gopkg.in/yaml.v3"
)

const (
	pluginName       = "cpa-mistral-normalizer"
	pluginVersion    = "0.2.0"
	pluginAuthor     = "batuhan4"
	pluginRepository = "https://github.com/Batuhan4/cpa-mistral-normalizer"

	// schemaVersion is the RPC JSON contract this plugin implements. The
	// normalizer and interceptor hooks used here are supported by schema 1.
	schemaVersion uint32 = 1

	methodPluginRegister    = "plugin.register"
	methodPluginReconfigure = "plugin.reconfigure"
	methodPluginQuiesce     = "plugin.quiesce"
	methodPluginShutdown    = "plugin.shutdown"
	methodNormalizeBefore   = "response.normalize_before"

	codeInternal      = "internal_error"
	codeInvalidMethod = "invalid_method"
	codeUnknownMethod = "unknown_method"
	codeTooLarge      = "request_too_large"
	codeBadRequest    = "bad_request"
	codeBadConfig     = "invalid_config"
)

// defaultModels is used when the `models` setting is absent or empty.
var defaultModels = []string{"*"}

// settings is the parsed plugin configuration. It is immutable once stored.
type settings struct {
	models             []string
	stripResponseError bool
	vibeModels         []string
	vibeUserAgent      string
}

func defaultSettings() *settings {
	return &settings{models: append([]string(nil), defaultModels...), stripResponseError: true}
}

// matchModel reports whether the upstream model name matches a configured
// pattern. Patterns use path.Match syntax and compare case-insensitively.
func (s *settings) matchModel(model string) bool {
	model = strings.ToLower(baseModelName(model))
	if model == "" {
		return false
	}
	for _, pattern := range s.models {
		if ok, err := path.Match(strings.ToLower(pattern), model); err == nil && ok {
			return true
		}
	}
	return false
}

// baseModelName drops CLIProxyAPI's thinking suffix, e.g. "model(high)".
func baseModelName(model string) string {
	model = strings.TrimSpace(model)
	if strings.HasSuffix(model, ")") {
		if i := strings.LastIndex(model, "("); i > 0 {
			model = model[:i]
		}
	}
	return strings.TrimSpace(model)
}

type rawConfig struct {
	Models             any      `yaml:"models"`
	StripResponseError *bool    `yaml:"strip_response_error"`
	VibeModels         []string `yaml:"vibe_models"`
	VibeVersion        string   `yaml:"vibe_version"`
}

// parseSettings reads the plugins.configs.<id> block the host passes as YAML.
// Host keys such as enabled and priority are ignored.
func parseSettings(configYAML []byte) (*settings, error) {
	out := defaultSettings()
	if len(strings.TrimSpace(string(configYAML))) == 0 {
		return out, nil
	}
	var raw rawConfig
	if err := yaml.Unmarshal(configYAML, &raw); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	var models []string
	switch v := raw.Models.(type) {
	case nil:
	case string:
		models = splitList(v)
	case []any:
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("models: every entry must be a string")
			}
			models = append(models, splitList(s)...)
		}
	default:
		return nil, fmt.Errorf("models: want a list of strings or a comma-separated string")
	}
	for _, pattern := range models {
		if _, err := path.Match(pattern, ""); err != nil {
			return nil, fmt.Errorf("models: bad pattern %q", pattern)
		}
	}
	if len(models) > 0 {
		out.models = models
	}
	if raw.StripResponseError != nil {
		out.stripResponseError = *raw.StripResponseError
	}
	if len(raw.VibeModels) > 0 {
		for _, model := range raw.VibeModels {
			if strings.TrimSpace(model) == "" || strings.ContainsAny(model, "*?[]") {
				return nil, fmt.Errorf("vibe_models: use explicit upstream model names, without globs")
			}
		}
		if !validVibeVersion(raw.VibeVersion) {
			return nil, fmt.Errorf("vibe_version: set a numeric major.minor.patch version when vibe_models is enabled")
		}
		out.vibeModels = append([]string(nil), raw.VibeModels...)
		out.vibeUserAgent = "mistral-client-python/Mistral-Vibe/" + raw.VibeVersion
	}
	return out, nil
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// Plugin holds the active settings behind an atomic pointer so
// reconfiguration never races with in-flight normalizer calls.
type Plugin struct {
	cfg atomic.Pointer[settings]
}

func newPlugin() *Plugin {
	p := &Plugin{}
	p.cfg.Store(defaultSettings())
	return p
}

var thePlugin = newPlugin()

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}

type envelopeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func okEnvelope(result any) ([]byte, bool) {
	raw, err := json.Marshal(result)
	if err != nil {
		return errorEnvelope(codeInternal, "encode result"), false
	}
	out, err := json.Marshal(envelope{OK: true, Result: raw})
	if err != nil {
		return errorEnvelope(codeInternal, "encode envelope"), false
	}
	return out, true
}

func errorEnvelope(code, message string) []byte {
	out, _ := json.Marshal(envelope{Error: &envelopeError{Code: code, Message: pluginName + ": " + message}})
	return out
}

type lifecycleRequest struct {
	ConfigYAML    []byte `json:"config_yaml"`
	SchemaVersion uint32 `json:"schema_version"`
}

type configField struct {
	Name        string
	Type        string
	Default     any
	Description string
}

type metadata struct {
	Name             string
	Version          string
	Author           string
	GitHubRepository string
	Logo             string
	ConfigFields     []configField
}

type capabilities struct {
	ResponseBeforeTranslator bool `json:"response_before_translator"`
	RequestInterceptor       bool `json:"request_interceptor,omitempty"`
	RequestNormalizer        bool `json:"request_normalizer,omitempty"`
}

type registration struct {
	SchemaVersion uint32       `json:"schema_version"`
	Metadata      metadata     `json:"metadata"`
	Capabilities  capabilities `json:"capabilities"`
}

// transformRequest mirrors the host's ResponseTransformRequest (no JSON tags
// on the host side, so field names are the Go names; []byte is base64). The
// two request bodies stay raw: they are decoded only when the model name the
// host passes does not match, so ordinary traffic never pays for them.
type transformRequest struct {
	FromFormat        string
	ToFormat          string
	Model             string
	Stream            bool
	OriginalRequest   json.RawMessage
	TranslatedRequest json.RawMessage
	Body              []byte
}

// payloadResponse mirrors the host's PayloadResponse. An empty Body tells the
// host to keep the payload it already has, byte for byte.
type payloadResponse struct {
	Body []byte `json:",omitempty"`
}

func pluginMetadata() metadata {
	return metadata{
		Name:             pluginName,
		Version:          pluginVersion,
		Author:           pluginAuthor,
		GitHubRepository: pluginRepository,
		ConfigFields: []configField{
			{Name: "vibe_models", Type: "array", Default: []string{}, Description: "Opt-in explicit upstream model names for the Vibe request profile. Use only names exclusive to a Mistral route; shared aliases cannot establish provider identity."},
			{Name: "vibe_version", Type: "string", Default: "", Description: "Verified Vibe CLI major.minor.patch version. Required with vibe_models; sets the Mistral SDK User-Agent profile."},
			{
				Name:        "models",
				Type:        "array",
				Default:     defaultModels,
				Description: "Upstream model names to normalize (path.Match globs, case-insensitive). Default [\"*\"]: every OpenAI-format upstream response, which is safe because only list-shaped content is rewritten.",
			},
			{
				Name:        "strip_response_error",
				Type:        "boolean",
				Default:     true,
				Description: "Remove Mistral's non-standard choices[].response_error validation object from matched responses.",
			},
		},
	}
}

func (p *Plugin) dispatch(method string, request []byte) (out []byte, ok bool) {
	defer func() {
		if recover() != nil {
			out, ok = errorEnvelope(codeInternal, "internal error"), false
		}
	}()
	switch method {
	case methodPluginRegister, methodPluginReconfigure:
		return p.register(request)
	case methodPluginQuiesce, methodPluginShutdown:
		return okEnvelope(struct{}{})
	case "request.normalize":
		return p.normalizeVibeRequest(request)
	case "request.intercept_before":
		return okEnvelope(struct{}{})
	case "request.intercept_after":
		return p.interceptVibe(request)
	case methodNormalizeBefore:
		return p.normalizeBefore(request)
	default:
		if len(method) > 64 {
			method = method[:64]
		}
		return errorEnvelope(codeUnknownMethod, "unknown method "+method), false
	}
}

func (p *Plugin) register(request []byte) ([]byte, bool) {
	var req lifecycleRequest
	if len(request) > 0 {
		if err := json.Unmarshal(request, &req); err != nil {
			return errorEnvelope(codeBadRequest, "decode lifecycle request"), false
		}
	}
	cfg, err := parseSettings(req.ConfigYAML)
	if err != nil {
		return errorEnvelope(codeBadConfig, err.Error()), false
	}
	p.cfg.Store(cfg)
	return okEnvelope(registration{
		SchemaVersion: schemaVersion,
		Metadata:      pluginMetadata(),
		Capabilities:  capabilities{ResponseBeforeTranslator: true, RequestInterceptor: len(cfg.vibeModels) > 0, RequestNormalizer: len(cfg.vibeModels) > 0},
	})
}

func (p *Plugin) normalizeBefore(request []byte) ([]byte, bool) {
	req, err := decodeTransformRequest(request)
	if err != nil {
		return errorEnvelope(codeBadRequest, "decode transform request"), false
	}
	out := p.cfg.Load().normalize(req)
	return okEnvelope(payloadResponse{Body: out})
}

var (
	markOriginal   = []byte(`,"OriginalRequest":`)
	markTranslated = []byte(`,"TranslatedRequest":`)
	markBody       = []byte(`,"Body":`)
)

// decodeTransformRequest decodes the host's request without scanning the two
// request bodies. The host attaches the full client and provider requests to
// every call, including every stream chunk, so a plain json.Unmarshal would
// walk a whole conversation per chunk for every provider. The host encodes
// the struct with encoding/json in field order, and base64 strings hold no
// quotes, so the small header fields and the trailing Body can be cut out
// directly. Anything unexpected falls back to the full decoder.
func decodeTransformRequest(request []byte) (transformRequest, error) {
	var req transformRequest
	i := bytes.Index(request, markOriginal)
	j := bytes.LastIndex(request, markBody)
	if i > 0 && j > i && bytes.HasSuffix(request, []byte("}")) {
		header := make([]byte, 0, i+1)
		header = append(header, request[:i]...)
		header = append(header, '}')
		var head struct {
			FromFormat string
			ToFormat   string
			Model      string
			Stream     bool
		}
		var body []byte
		if json.Unmarshal(header, &head) == nil && json.Unmarshal(request[j+len(markBody):len(request)-1], &body) == nil {
			req.FromFormat, req.ToFormat, req.Model, req.Stream = head.FromFormat, head.ToFormat, head.Model, head.Stream
			req.Body = body
			if k := bytes.Index(request[i:j], markTranslated); k >= 0 {
				req.TranslatedRequest = json.RawMessage(request[i+k+len(markTranslated) : j])
			}
			return req, nil
		}
	}
	err := json.Unmarshal(request, &req)
	return req, err
}

// normalize returns the rewritten upstream payload, or nil to keep it as is.
func (s *settings) normalize(req transformRequest) []byte {
	// The hook runs for every upstream response of every provider. Cheap
	// checks first: OpenAI chat-completions format, and a body that holds
	// something this plugin would change at all.
	if req.FromFormat != "openai" || !mayNeedChange(req.Body, s.stripResponseError) {
		return nil
	}
	if !s.matchModel(req.Model) && !s.matchModel(translatedModel(req.TranslatedRequest)) {
		return nil
	}
	out, changed := normalizePayload(req.Body, s.stripResponseError)
	if !changed {
		return nil
	}
	return out
}

// translatedModel returns the model in the provider request body (the name
// actually sent upstream), or "".
func translatedModel(raw json.RawMessage) string {
	var b64 []byte
	if len(raw) == 0 || json.Unmarshal(raw, &b64) != nil || len(b64) == 0 {
		return ""
	}
	var body struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(b64, &body) != nil {
		return ""
	}
	return body.Model
}
