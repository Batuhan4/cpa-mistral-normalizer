//go:build cabitest

package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// These tests run the real exported C entry points (cliproxy_plugin_init,
// cliproxyPluginCall, cliproxyPluginFree, cliproxyPluginShutdown) against an
// in-process C-ABI test host.
func TestCABI(t *testing.T) {
	t.Run("init validation", func(t *testing.T) {
		if rc, _, _ := cabiTestInit(1, true, false, false); rc == 0 {
			t.Fatal("nil host must be refused")
		}
		if rc, _, _ := cabiTestInit(1, false, true, false); rc == 0 {
			t.Fatal("nil plugin table must be refused")
		}
		if rc, _, _ := cabiTestInit(2, false, false, false); rc == 0 {
			t.Fatal("foreign ABI version must be refused")
		}
		if rc, _, _ := cabiTestInit(1, false, false, true); rc == 0 {
			t.Fatal("host without call must be refused")
		}
		rc, abi, complete := cabiTestInit(1, false, false, false)
		if rc != 0 || abi != 1 || !complete {
			t.Fatalf("valid init: rc=%d abi=%d complete=%v", rc, abi, complete)
		}
	})

	t.Run("call argument validation", func(t *testing.T) {
		m := methodPluginRegister
		if rc, _ := cabiTestCall(&m, nil, 0, true); rc == 0 {
			t.Fatal("nil response buffer must fail")
		}
		rc, out := cabiTestCall(nil, nil, 0, false)
		if rc == 0 || !strings.Contains(string(out), "method is required") {
			t.Fatalf("nil method: rc=%d %s", rc, out)
		}
		rc, out = cabiTestCall(&m, []byte("x"), maxRequestBytes+1, false)
		if rc == 0 || !strings.Contains(string(out), codeTooLarge) {
			t.Fatalf("oversized length: rc=%d %s", rc, out)
		}
	})

	t.Run("register and normalize through the C ABI", func(t *testing.T) {
		m := methodPluginRegister
		req, _ := json.Marshal(lifecycleRequest{ConfigYAML: []byte("models: [m]\n"), SchemaVersion: 9})
		rc, out := cabiTestCall(&m, req, len(req), false)
		if rc != 0 || !strings.Contains(string(out), `"response_before_translator":true`) {
			t.Fatalf("register: rc=%d %s", rc, out)
		}
		m = methodNormalizeBefore
		req, _ = json.Marshal(map[string]any{"FromFormat": "openai", "Model": "m", "Stream": true, "Body": []byte(streamTransition)})
		rc, out = cabiTestCall(&m, req, len(req), false)
		var env envelope
		if rc != 0 || json.Unmarshal(out, &env) != nil || !env.OK {
			t.Fatalf("normalize: rc=%d %s", rc, out)
		}
		var resp struct{ Body []byte }
		if json.Unmarshal(env.Result, &resp) != nil || !strings.Contains(string(resp.Body), `"content":"391"`) {
			t.Fatalf("normalize result: %s", env.Result)
		}
	})

	t.Run("unknown method fails cleanly", func(t *testing.T) {
		m := "executor.execute"
		rc, out := cabiTestCall(&m, []byte("{}"), 2, false)
		if rc == 0 || !strings.Contains(string(out), codeUnknownMethod) {
			t.Fatalf("rc=%d %s", rc, out)
		}
	})

	t.Run("shutdown and re-init", func(t *testing.T) {
		cabiTestShutdown()
		// CPA may reload the same library.
		if rc, _, _ := cabiTestInit(1, false, false, false); rc != 0 {
			t.Fatal("re-init failed")
		}
		cabiTestShutdown()
	})
}
