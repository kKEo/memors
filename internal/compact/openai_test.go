package compact

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNewOpenAIValidation(t *testing.T) {
	cases := []struct {
		name, url, model, key string
		allowRemote           bool
		wantErr               string
	}{
		{"no url", "", "m", "", false, "MEMORS_OPENAI_URL"},
		{"no model", "http://127.0.0.1:1234/v1", "", "", false, "MEMORS_OPENAI_MODEL"},
		{"no scheme", "localhost/v1", "m", "", false, "not an http or https URL"},
		{"remote refused", "https://api.example.com/v1", "m", "k", false, "not loopback"},
		{"remote key in clear text", "http://box.example:8000/v1", "m", "k", true, "not https"},
		{"remote https", "https://api.example.com/v1", "m", "k", true, ""},
		{"remote http without a key", "http://box.example:8000/v1", "m", "", true, ""},
		{"loopback http with a key", "http://localhost:1234/v1", "m", "k", false, ""},
	}
	for _, c := range cases {
		_, err := NewOpenAI(c.url, c.model, c.key, c.allowRemote)
		switch {
		case c.wantErr == "" && err != nil:
			t.Errorf("%s: unexpected error %v", c.name, err)
		case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
			t.Errorf("%s: error %v, want one containing %q", c.name, err, c.wantErr)
		}
	}
	o, err := NewOpenAI("http://127.0.0.1:1234/v1/chat/completions/", "m", "", false)
	if err != nil || o.URL != "http://127.0.0.1:1234/v1" {
		t.Errorf("base URL = %q, %v; want the part before /chat/completions", o.URL, err)
	}
}

// openAIServer answers every chat completion with content as the message.
func openAIServer(t *testing.T, status int, content string, seen *http.Request, body *map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = *r
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, body); err != nil {
			t.Errorf("request body is not JSON: %v", err)
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": content}}},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestOpenAIWritePage(t *testing.T) {
	var seen http.Request
	var body map[string]any
	srv := openAIServer(t, http.StatusOK, `{"title":"Quorum","content":"Writes need a majority (memo://chunk/1)."}`, &seen, &body)
	o, err := NewOpenAI(srv.URL+"/v1", "local-model", "secret", false)
	if err != nil {
		t.Fatal(err)
	}
	var p PagePayload
	p.Entity.Canonical = "Quorum"
	p.MustCover = []string{"writes need a majority"}
	res, err := o.WritePage(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "Quorum" || !strings.Contains(res.Content, "majority") || res.Reason != "written by openai/local-model" {
		t.Errorf("result = %+v", res)
	}
	if seen.Method != http.MethodPost || seen.URL.Path != "/v1/chat/completions" {
		t.Errorf("request = %s %s, want POST /v1/chat/completions", seen.Method, seen.URL.Path)
	}
	if got := seen.Header.Get("Authorization"); got != "Bearer secret" {
		t.Errorf("Authorization = %q", got)
	}
	if body["model"] != "local-model" || body["stream"] != false {
		t.Errorf("body model/stream = %v/%v", body["model"], body["stream"])
	}
	rf, _ := body["response_format"].(map[string]any)
	if rf["type"] != "json_schema" {
		t.Errorf("response_format = %v, want a json_schema", body["response_format"])
	}
	msgs, _ := body["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("messages = %v", body["messages"])
	}
	prompt, _ := msgs[0].(map[string]any)["content"].(string)
	for _, want := range []string{`titled "Quorum"`, "- writes need a majority", "Reply with one JSON object"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
}

func TestOpenAINoKeyNoHeader(t *testing.T) {
	var seen http.Request
	var body map[string]any
	srv := openAIServer(t, http.StatusOK, `{"title":"T","content":"C"}`, &seen, &body)
	o, _ := NewOpenAI(srv.URL, "m", "", false)
	if _, err := o.WriteOverview(context.Background(), OverviewPayload{Namespace: "default"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := seen.Header["Authorization"]; ok {
		t.Error("Authorization header sent without a key")
	}
}

func TestOpenAIReplyShapes(t *testing.T) {
	cases := []struct {
		name, content, wantErr string
		status                 int
	}{
		{"code fence", "```json\n{\"title\":\"T\",\"content\":\"C\"}\n```", "", http.StatusOK},
		{"thinking block first", "<think>plan</think>\n{\"title\":\"T\",\"content\":\"C\"}", "", http.StatusOK},
		{"prose", "Here is the page.", "did not return the requested JSON", http.StatusOK},
		{"empty page", `{"title":"T","content":"  "}`, "empty page", http.StatusOK},
		{"server error", "", "HTTP 401", http.StatusUnauthorized},
	}
	for _, c := range cases {
		var seen http.Request
		var body map[string]any
		srv := openAIServer(t, c.status, c.content, &seen, &body)
		o, _ := NewOpenAI(srv.URL, "m", "", false)
		res, err := o.WriteTopic(context.Background(), TopicPayload{})
		switch {
		case c.wantErr == "" && (err != nil || res.Content != "C"):
			t.Errorf("%s: result %+v, error %v", c.name, res, err)
		case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
			t.Errorf("%s: error %v, want one containing %q", c.name, err, c.wantErr)
		}
	}
}
