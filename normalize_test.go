package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

// Payload shapes below are recorded from Mistral's chat-completions API
// (ids shortened). They are the contract this plugin is written against.

const nonStreamThinking = `{"id":"abc","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","tool_calls":null,"content":[{"type":"thinking","thinking":[{"type":"text","text":"17*23 = 391."},{"type":"text","text":" Answer only."}],"closed":true},{"type":"text","text":"391"}]},"finish_reason":"stop"}],"usage":{"prompt_tokens":43,"total_tokens":64,"completion_tokens":21,"completion_tokens_details":{"reasoning_tokens":18}}}`

const streamRole = `data: {"id":"abc","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`

const streamThinking = `data: {"id":"abc","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"index":0,"content":[{"type":"thinking","thinking":[{"type":"text","text":" need answer only"}],"closed":true}]},"finish_reason":null}]}`

const streamTransition = `data: {"id":"abc","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"index":0,"content":[{"type":"thinking","thinking":[{"type":"text","text":" only number."}],"closed":true},{"type":"text","text":"391"}]},"finish_reason":"stop","response_error":{"format_error":null,"content_validation":["valid_think_chunk","valid_text_chunk"],"tool_calls_validation":[],"extra_tags":[]}}],"usage":{"prompt_tokens":43,"total_tokens":64,"completion_tokens":21,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":18}}}`

const streamPlainText = `data: {"id":"abc","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":" and more"},"finish_reason":null}]}`

type decoded struct {
	Choices []struct {
		Message       map[string]json.RawMessage `json:"message"`
		Delta         map[string]json.RawMessage `json:"delta"`
		FinishReason  json.RawMessage            `json:"finish_reason"`
		ResponseError json.RawMessage            `json:"response_error"`
	} `json:"choices"`
	Usage json.RawMessage `json:"usage"`
}

func decode(t *testing.T, body []byte) decoded {
	t.Helper()
	_, doc := splitSSE(body)
	var d decoded
	if err := json.Unmarshal(doc, &d); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, body)
	}
	return d
}

func str(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("want a JSON string, got %s", raw)
	}
	return s
}

func compact(t *testing.T, raw string) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, []byte(raw)); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestNonStreamThinkingAndText(t *testing.T) {
	out, changed := normalizePayload([]byte(nonStreamThinking), true)
	if !changed {
		t.Fatal("want a rewrite")
	}
	d := decode(t, out)
	msg := d.Choices[0].Message
	if got := str(t, msg["content"]); got != "391" {
		t.Fatalf("content %q", got)
	}
	if got := str(t, msg["reasoning_content"]); got != "17*23 = 391. Answer only." {
		t.Fatalf("reasoning_content %q", got)
	}
	if string(msg["tool_calls"]) != "null" || str(t, msg["role"]) != "assistant" {
		t.Fatalf("other message fields changed: %v", msg)
	}
	if string(d.Usage) != `{"prompt_tokens":43,"total_tokens":64,"completion_tokens":21,"completion_tokens_details":{"reasoning_tokens":18}}` {
		t.Fatalf("usage changed: %s", d.Usage)
	}
	if bytes.HasPrefix(out, []byte("data:")) {
		t.Fatal("non-stream output must not gain an SSE prefix")
	}
}

func TestStreamPhases(t *testing.T) {
	t.Run("role chunk with empty string passes through", func(t *testing.T) {
		out, changed := normalizePayload([]byte(streamRole), true)
		if changed || string(out) != streamRole {
			t.Fatalf("changed=%v out=%s", changed, out)
		}
	})
	t.Run("thinking-only delta", func(t *testing.T) {
		out, changed := normalizePayload([]byte(streamThinking), true)
		if !changed || !bytes.HasPrefix(out, []byte("data: {")) {
			t.Fatalf("changed=%v out=%s", changed, out)
		}
		delta := decode(t, out).Choices[0].Delta
		if _, ok := delta["content"]; ok {
			t.Fatalf("thinking-only delta must not carry content: %s", delta["content"])
		}
		if got := str(t, delta["reasoning_content"]); got != " need answer only" {
			t.Fatalf("reasoning_content %q", got)
		}
	})
	t.Run("transition delta", func(t *testing.T) {
		out, changed := normalizePayload([]byte(streamTransition), true)
		if !changed {
			t.Fatal("want a rewrite")
		}
		d := decode(t, out)
		c := d.Choices[0]
		if got := str(t, c.Delta["content"]); got != "391" {
			t.Fatalf("content %q", got)
		}
		if got := str(t, c.Delta["reasoning_content"]); got != " only number." {
			t.Fatalf("reasoning_content %q", got)
		}
		if string(c.FinishReason) != `"stop"` {
			t.Fatalf("finish_reason %s", c.FinishReason)
		}
		if c.ResponseError != nil {
			t.Fatalf("response_error kept: %s", c.ResponseError)
		}
		want := `{"prompt_tokens":43,"total_tokens":64,"completion_tokens":21,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":18}}`
		if string(d.Usage) != want {
			t.Fatalf("usage changed: %s", d.Usage)
		}
	})
	t.Run("transition delta keeps response_error when not stripping", func(t *testing.T) {
		out, _ := normalizePayload([]byte(streamTransition), false)
		if decode(t, out).Choices[0].ResponseError == nil {
			t.Fatal("response_error must stay when strip_response_error is false")
		}
	})
	t.Run("plain string delta passes through", func(t *testing.T) {
		out, changed := normalizePayload([]byte(streamPlainText), true)
		if changed || string(out) != streamPlainText {
			t.Fatalf("changed=%v out=%s", changed, out)
		}
	})
	t.Run("done marker passes through", func(t *testing.T) {
		for _, in := range []string{"data: [DONE]", "[DONE]", "", "data: "} {
			out, changed := normalizePayload([]byte(in), true)
			if changed || string(out) != in {
				t.Fatalf("%q: changed=%v out=%q", in, changed, out)
			}
		}
	})
	t.Run("prefix without space", func(t *testing.T) {
		in := "data:" + streamThinking[len("data: "):]
		out, changed := normalizePayload([]byte(in), true)
		if !changed || !bytes.HasPrefix(out, []byte("data: {")) {
			t.Fatalf("changed=%v out=%s", changed, out)
		}
	})
}

func TestTextOnlyListHasNoReasoning(t *testing.T) {
	in := `{"choices":[{"index":0,"message":{"role":"assistant","content":[{"type":"text","text":"Hello"},{"type":"text","text":" world"}]},"finish_reason":"stop"}]}`
	out, changed := normalizePayload([]byte(in), true)
	if !changed {
		t.Fatal("want a rewrite")
	}
	msg := decode(t, out).Choices[0].Message
	if got := str(t, msg["content"]); got != "Hello world" {
		t.Fatalf("content %q", got)
	}
	if _, ok := msg["reasoning_content"]; ok {
		t.Fatal("no thinking chunk, so no reasoning_content")
	}
}

func TestPlainStringResponsePassesThrough(t *testing.T) {
	in := `{"id":"x","choices":[{"index":0,"message":{"role":"assistant","content":"391","reasoning_content":"r"},"finish_reason":"stop"}],"usage":{"total_tokens":3}}`
	for _, strip := range []bool{true, false} {
		out, changed := normalizePayload([]byte(in), strip)
		if changed || string(out) != in {
			t.Fatalf("strip=%v changed=%v out=%s", strip, changed, out)
		}
	}
}

func TestResponseErrorStrippedFromStringContent(t *testing.T) {
	in := `{"choices":[{"index":0,"message":{"role":"assistant","content":"391"},"finish_reason":"stop","response_error":{"format_error":null}}]}`
	out, changed := normalizePayload([]byte(in), true)
	if !changed {
		t.Fatal("want response_error removed")
	}
	want := `{"choices":[{"finish_reason":"stop","index":0,"message":{"role":"assistant","content":"391"}}]}`
	if compact(t, string(out)) != want {
		t.Fatalf("got %s", out)
	}
	if out2, changed := normalizePayload([]byte(in), false); changed || string(out2) != in {
		t.Fatal("strip=false must leave the payload alone")
	}
}

func TestToolCallsUntouched(t *testing.T) {
	toolCalls := `[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a.txt\"}"},"index":0}]`
	in := `{"choices":[{"index":0,"message":{"role":"assistant","tool_calls":` + toolCalls + `,"content":[{"type":"thinking","thinking":[{"type":"text","text":"call the tool"}],"closed":true}]},"finish_reason":"tool_calls"}]}`
	out, changed := normalizePayload([]byte(in), true)
	if !changed {
		t.Fatal("want a rewrite")
	}
	msg := decode(t, out).Choices[0].Message
	if string(msg["tool_calls"]) != toolCalls {
		t.Fatalf("tool_calls changed:\n got %s\nwant %s", msg["tool_calls"], toolCalls)
	}
	if string(msg["content"]) != "null" {
		t.Fatalf("content with tool calls and no text: want null, got %s", msg["content"])
	}
	if got := str(t, msg["reasoning_content"]); got != "call the tool" {
		t.Fatalf("reasoning_content %q", got)
	}

	streamTool := `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"id":"call_1","function":{"name":"f","arguments":"{}"},"index":0}]},"finish_reason":null}]}`
	if out, changed := normalizePayload([]byte(streamTool), true); changed || string(out) != streamTool {
		t.Fatalf("tool-call delta must pass through: %s", out)
	}
}

func TestEmptyThinkingOnlyNonStream(t *testing.T) {
	in := `{"choices":[{"index":0,"message":{"role":"assistant","content":[{"type":"thinking","thinking":[{"type":"text","text":"hm"}],"closed":false}]},"finish_reason":"length"}]}`
	out, _ := normalizePayload([]byte(in), true)
	msg := decode(t, out).Choices[0].Message
	if string(msg["content"]) != `""` {
		t.Fatalf("content %s", msg["content"])
	}
}

func TestUnknownChunkLeavesContent(t *testing.T) {
	in := `{"choices":[{"index":0,"message":{"role":"assistant","content":[{"type":"image_url","image_url":"x"},{"type":"text","text":"a"}]}}]}`
	out, changed := normalizePayload([]byte(in), true)
	if changed || string(out) != in {
		t.Fatalf("changed=%v out=%s", changed, out)
	}
}

func TestPreviousReasoningIsKept(t *testing.T) {
	in := `{"choices":[{"index":0,"message":{"reasoning_content":"a","content":[{"type":"thinking","thinking":"b"},{"type":"text","text":"c"}]}}]}`
	out, _ := normalizePayload([]byte(in), true)
	msg := decode(t, out).Choices[0].Message
	if str(t, msg["reasoning_content"]) != "ab" || str(t, msg["content"]) != "c" {
		t.Fatalf("got %v", msg)
	}
}

func TestNoHTMLEscaping(t *testing.T) {
	in := `{"choices":[{"index":0,"message":{"content":[{"type":"text","text":"a<b && c>d"}]}}]}`
	out, _ := normalizePayload([]byte(in), true)
	if !bytes.Contains(out, []byte(`"a<b && c>d"`)) {
		t.Fatalf("HTML-escaped output: %s", out)
	}
}

func TestMalformedInputsPassThrough(t *testing.T) {
	for _, in := range []string{
		`{`, `[]`, `{"choices":"x"}`, `{"choices":[1,null,"x"]}`, `{"choices":[{"message":null}]}`,
		`{"choices":[{"message":{"content":[1]}}]}`, `{"choices":[{"message":{"content":[{"type":"text","text":5}]}}]}`,
		`{"choices":[{"message":{"content":[{"type":"thinking","thinking":[{"text":5}]}]}}]}`, `{"no":"choices"}`,
	} {
		out, changed := normalizePayload([]byte(in), true)
		if changed || string(out) != in {
			t.Fatalf("%s: changed=%v out=%s", in, changed, out)
		}
	}
}

func TestMayNeedChange(t *testing.T) {
	cases := map[string]bool{
		streamThinking:     true,
		streamTransition:   true,
		nonStreamThinking:  true,
		streamRole:         false,
		streamPlainText:    false,
		`{"content" : [`:   true,
		`{"content":"[x"}`: false,
		"data: [DONE]":     false,
	}
	for in, want := range cases {
		if got := mayNeedChange([]byte(in), false); got != want {
			t.Fatalf("%s: got %v want %v", in, got, want)
		}
	}
	if !mayNeedChange([]byte(`{"response_error":{}}`), true) || mayNeedChange([]byte(`{"response_error":{}}`), false) {
		t.Fatal("response_error detection")
	}
}

func BenchmarkUnrelatedChunk(b *testing.B) {
	body := []byte(streamPlainText)
	for i := 0; i < b.N; i++ {
		_ = mayNeedChange(body, true)
	}
}

func BenchmarkTransitionChunk(b *testing.B) {
	body := []byte(streamTransition)
	for i := 0; i < b.N; i++ {
		_, _ = normalizePayload(body, true)
	}
}

// BenchmarkUnrelatedEnvelope measures the plugin-side cost of one call the
// host makes for an unrelated stream chunk with a large conversation attached
// (the host sends both request bodies with every chunk).
func BenchmarkUnrelatedEnvelope(b *testing.B) {
	p := newPlugin()
	big := bytes.Repeat([]byte(`{"role":"user","content":"lorem ipsum dolor sit amet"},`), 5000) // ~250 KB
	req, _ := json.Marshal(hostTransformRequest{
		FromFormat: "openai", ToFormat: "openai-response", Model: "other", Stream: true,
		OriginalRequest: big, TranslatedRequest: big, Body: []byte(streamPlainText),
	})
	b.SetBytes(int64(len(req)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = p.dispatch(methodNormalizeBefore, req)
	}
}

// BenchmarkHostEncode approximates the host's own per-call cost (it encodes
// the same struct before every call); it is independent of this plugin.
func BenchmarkHostEncode(b *testing.B) {
	big := bytes.Repeat([]byte(`{"role":"user","content":"lorem ipsum dolor sit amet"},`), 5000)
	r := hostTransformRequest{FromFormat: "openai", Model: "other", Stream: true, OriginalRequest: big, TranslatedRequest: big, Body: []byte(streamPlainText)}
	for i := 0; i < b.N; i++ {
		_, _ = json.Marshal(r)
	}
}
