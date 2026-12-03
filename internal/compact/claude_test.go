package compact

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// claudeCall is what the fake Messages endpoint saw.
type claudeCall struct {
	method, path string
	header       http.Header
	body         map[string]any
}

// claudeServer answers every request with status and reply, and records it.
func claudeServer(t *testing.T, status int, reply string, call *claudeCall) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		*call = claudeCall{method: r.Method, path: r.URL.Path, header: r.Header.Clone()}
		if err := json.Unmarshal(raw, &call.body); err != nil {
			t.Errorf("request body is not JSON: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// claudeMessage is a Messages API reply whose only text block is text.
func claudeMessage(t *testing.T, stopReason, text string, extra map[string]any) string {
	t.Helper()
	m := map[string]any{
		"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-opus-5-5",
		"content":     []map[string]any{{"type": "text", "text": text}},
		"stop_reason": stopReason,
		"usage":       map[string]any{"input_tokens": 10, "output_tokens": 20},
	}
	for k, v := range extra {
		m[k] = v
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// claudeTestClient is a first-party executor pointed at the fake server,
// blind to the credentials of the machine the test runs on.
func claudeTestClient(model, url string) *Claude {
	return NewClaude(model, option.WithoutEnvironmentDefaults(), option.WithBaseURL(url), option.WithAPIKey("test-key"), option.WithMaxRetries(0))
}

const claudePage = `{"title":"Quorum","content":"Writes need a majority (memo://chunk/1)."}`

func TestClaudeWritePage(t *testing.T) {
	var call claudeCall
	srv := claudeServer(t, http.StatusOK, claudeMessage(t, "end_turn", claudePage, nil), &call)
	c := claudeTestClient("", srv.URL)
	if c.Name() != "claude/claude-opus-5-5" {
		t.Errorf("Name = %q, want the default model", c.Name())
	}
	var p PagePayload
	p.Entity.Canonical = "Quorum"
	p.MustCover = []string{"writes need a majority"}
	res, err := c.WritePage(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "Quorum" || !strings.Contains(res.Content, "majority") || res.Reason != "written by claude/claude-opus-5-5" {
		t.Errorf("result = %+v", res)
	}
	if call.method != http.MethodPost || call.path != "/v1/messages" {
		t.Errorf("request = %s %s, want POST /v1/messages", call.method, call.path)
	}
	if call.body["model"] != "claude-opus-5-5" || call.body["max_tokens"] != float64(claudeMaxTokens) {
		t.Errorf("model/max_tokens = %v/%v", call.body["model"], call.body["max_tokens"])
	}
	for _, banned := range []string{"temperature", "top_p", "top_k", "thinking", "stream"} {
		if _, ok := call.body[banned]; ok {
			t.Errorf("request sets %q", banned)
		}
	}
	oc, _ := call.body["output_config"].(map[string]any)
	format, _ := oc["format"].(map[string]any)
	schema, _ := format["schema"].(map[string]any)
	if format["type"] != "json_schema" || schema["additionalProperties"] != false {
		t.Errorf("output_config = %v, want a strict json_schema format", call.body["output_config"])
	}
	if _, ok := oc["effort"]; ok {
		t.Error("request sets an effort level")
	}
	msgs, _ := call.body["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("messages = %v", call.body["messages"])
	}
	if raw, _ := json.Marshal(msgs[0]); !strings.Contains(string(raw), "- writes need a majority") {
		t.Errorf("prompt lacks the fact to cover: %s", raw)
	}
	// The default model may be re-served by another model after a decline.
	if call.body["fallbacks"] != "default" || !strings.Contains(call.header.Get("Anthropic-Beta"), "server-side-fallback-2026-07-01") {
		t.Errorf("fallbacks = %v, beta = %q", call.body["fallbacks"], call.header.Get("Anthropic-Beta"))
	}
}

func TestClaudeNoFallbackForOtherModels(t *testing.T) {
	var call claudeCall
	srv := claudeServer(t, http.StatusOK, claudeMessage(t, "end_turn", claudePage, nil), &call)
	c := claudeTestClient("claude-haiku-4-5", srv.URL)
	if _, err := c.WriteOverview(context.Background(), OverviewPayload{Namespace: "default"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := call.body["fallbacks"]; ok || call.header.Get("Anthropic-Beta") != "" {
		t.Errorf("fallbacks sent for a model without them: body %v, beta %q", call.body["fallbacks"], call.header.Get("Anthropic-Beta"))
	}
	if call.body["model"] != "claude-haiku-4-5" {
		t.Errorf("model = %v", call.body["model"])
	}
}

func TestClaudeReplies(t *testing.T) {
	refusal := map[string]any{"stop_details": map[string]any{"type": "refusal", "category": "cyber", "explanation": "x"}}
	apiError := func(kind string) string {
		return `{"type":"error","error":{"type":"` + kind + `","message":"nope"}}`
	}
	cases := []struct {
		name, reply, wantErr string
		status               int
	}{
		{"code fence", claudeMessage(t, "end_turn", "```json\n"+claudePage+"\n```", nil), "", http.StatusOK},
		{"refusal", claudeMessage(t, "refusal", "", refusal), "declined to write this item (category cyber)", http.StatusOK},
		{"cut off", claudeMessage(t, "max_tokens", `{"title":"Q","content":"Writes ne`, nil), "cut off", http.StatusOK},
		{"prose", claudeMessage(t, "end_turn", "Here is the page.", nil), "did not return the requested JSON", http.StatusOK},
		{"empty page", claudeMessage(t, "end_turn", `{"title":"T","content":" "}`, nil), "empty page", http.StatusOK},
		{"bad key", apiError("authentication_error"), "check ANTHROPIC_API_KEY", http.StatusUnauthorized},
		{"unknown model", apiError("not_found_error"), `check the model name "claude-opus-5-5" (--model or MEMORS_CLAUDE_MODEL)`, http.StatusNotFound},
		{"rate limit", apiError("rate_limit_error"), "rate limited", http.StatusTooManyRequests},
		{"bad request", apiError("invalid_request_error"), "400", http.StatusBadRequest},
	}
	for _, tc := range cases {
		var call claudeCall
		srv := claudeServer(t, tc.status, tc.reply, &call)
		res, err := claudeTestClient("", srv.URL).WriteTopic(context.Background(), TopicPayload{})
		switch {
		case tc.wantErr == "" && (err != nil || res.Title != "Quorum"):
			t.Errorf("%s: result %+v, error %v", tc.name, res, err)
		case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
			t.Errorf("%s: error %v, want one containing %q", tc.name, err, tc.wantErr)
		}
	}
}

func TestNewClaudeFoundryValidation(t *testing.T) {
	cases := []struct{ name, key, resource, baseURL, wantErr string }{
		{"no key", "", "res", "", "ANTHROPIC_FOUNDRY_API_KEY"},
		{"no endpoint", "k", "", "", "ANTHROPIC_FOUNDRY_RESOURCE"},
		{"both endpoints", "k", "res", "https://res.services.ai.azure.com/anthropic/", "not both"},
		{"resource", "k", "res", "", ""},
		{"base url", "k", "", "https://res.services.ai.azure.com/anthropic/", ""},
	}
	for _, tc := range cases {
		_, err := NewClaudeFoundry("", tc.key, tc.resource, tc.baseURL)
		switch {
		case tc.wantErr == "" && err != nil:
			t.Errorf("%s: unexpected error %v", tc.name, err)
		case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
			t.Errorf("%s: error %v, want one containing %q", tc.name, err, tc.wantErr)
		}
	}
}

func TestClaudeFoundry(t *testing.T) {
	// A first-party credential in the environment must not reach Foundry.
	t.Setenv("ANTHROPIC_API_KEY", "first-party-key")
	var call claudeCall
	srv := claudeServer(t, http.StatusOK, claudeMessage(t, "end_turn", claudePage, nil), &call)
	c, err := NewClaudeFoundry("my-deployment", "foundry-key", "", srv.URL+"/anthropic/", option.WithMaxRetries(0))
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.WritePage(context.Background(), PagePayload{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != "written by claude-foundry/my-deployment" {
		t.Errorf("reason = %q", res.Reason)
	}
	if call.path != "/anthropic/v1/messages" || call.body["model"] != "my-deployment" {
		t.Errorf("request = %s, model %v", call.path, call.body["model"])
	}
	if got := call.header.Get("X-Api-Key"); got != "foundry-key" {
		t.Errorf("X-Api-Key = %q", got)
	}
	if auth := call.header.Get("Authorization"); strings.Contains(auth, "first-party-key") {
		t.Errorf("the first-party key was sent to Foundry: %q", auth)
	}
	if _, ok := call.body["fallbacks"]; ok || call.header.Get("Anthropic-Beta") != "" {
		t.Error("fallbacks sent to Foundry")
	}

	srv = claudeServer(t, http.StatusNotFound, `{"type":"error","error":{"type":"not_found_error","message":"nope"}}`, &call)
	c, _ = NewClaudeFoundry("my-deployment", "foundry-key", "", srv.URL+"/anthropic/", option.WithMaxRetries(0))
	if _, err := c.WritePage(context.Background(), PagePayload{}); err == nil || !strings.Contains(err.Error(), `deployment named "my-deployment"`) {
		t.Errorf("error %v, want the deployment hint", err)
	}
}
