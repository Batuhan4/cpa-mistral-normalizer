package main

import (
	"encoding/json"
	"testing"
)

func TestVibeProfile(t *testing.T) {
	p := newPlugin()
	reg := register(t, p, "vibe_models: [devstral-exclusive]\nvibe_version: 2.0.0\n")
	if !reg.Capabilities.RequestInterceptor {
		t.Fatal("missing request capability")
	}
	for _, tc := range []struct {
		name, method, format, model string
		want                        bool
	}{
		{"selected", "request.intercept_after", "openai", "devstral-exclusive(high)", true},
		{"before", "request.intercept_before", "openai", "devstral-exclusive", false},
		{"other route", "request.intercept_after", "openai", "shared-alias", false},
		{"other protocol", "request.intercept_after", "claude", "devstral-exclusive", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, ok := callEnvelope(t, p, tc.method, mustJSON(t, map[string]any{
				"ToFormat": tc.format, "Model": tc.model, "RequestedModel": "devstral-exclusive",
				"Body":    []byte(`{"messages":[{"role":"system","content":"keep"}]}`),
				"Headers": map[string][]string{"user-agent": {"original"}, "Authorization": {"secret-placeholder"}},
			}))
			if !ok {
				t.Fatal(env.Error)
			}
			var result struct {
				Headers      map[string][]string
				Body         []byte
				ClearHeaders []string
			}
			if err := json.Unmarshal(env.Result, &result); err != nil {
				t.Fatal(err)
			}
			if (len(result.Headers) > 0) != tc.want {
				t.Fatalf("result %s", env.Result)
			}
			if len(result.Body) > 0 {
				t.Fatal("modified body")
			}
			if tc.want && (result.Headers["User-Agent"][0] != "mistral-client-python/Mistral-Vibe/2.0.0" || len(result.Headers) != 1 || len(result.ClearHeaders) != 1) {
				t.Fatalf("result %s", env.Result)
			}
		})
	}
	register(t, p, "")
	if len(p.cfg.Load().vibeModels) != 0 {
		t.Fatal("reconfigure did not disable profile")
	}
}

func TestVibeConfigValidation(t *testing.T) {
	for _, cfg := range []string{
		"vibe_models: ['*']\nvibe_version: 2.0.0",
		"vibe_models: ['']\nvibe_version: 2.0.0",
		"vibe_models: [devstral]",
		"vibe_models: [devstral]\nvibe_version: '2.0.0\r\nInjected: yes'",
	} {
		if _, err := parseSettings([]byte(cfg)); err == nil {
			t.Fatalf("accepted %q", cfg)
		}
	}
	p := newPlugin()
	register(t, p, "vibe_models: [devstral]\nvibe_version: 2.0.0")
	env, ok := callEnvelope(t, p, "request.intercept_after", []byte("{"))
	if ok || env.Error == nil {
		t.Fatal("accepted malformed request")
	}
	env, ok = callEnvelope(t, p, methodPluginReconfigure, mustJSON(t, lifecycleRequest{ConfigYAML: []byte("vibe_models: ['*']")}))
	if ok || env.Error == nil || len(p.cfg.Load().vibeModels) == 0 {
		t.Fatal("invalid reconfigure replaced settings")
	}
}
