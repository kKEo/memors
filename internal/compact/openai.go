package compact

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// OpenAI is the optional executor for servers that speak the OpenAI chat
// completions API: LM Studio, llama.cpp's server, vLLM, Ollama's /v1, a
// gateway such as LiteLLM, or a hosted service. Like Ollama it is used only
// by the CLI; the server never calls it. Loopback by default
// (MEMORS_OPENAI_URL), structured output requested as a JSON schema.
type OpenAI struct {
	URL   string // the API base, e.g. http://127.0.0.1:1234/v1
	Model string
	Key   string // sent as a bearer token when set
	HTTP  *http.Client
}

// NewOpenAI validates the endpoint. rawURL is the API base, the part before
// /chat/completions. It must be loopback unless allowRemote, and a key is
// sent to another machine over https only.
func NewOpenAI(rawURL, model, key string, allowRemote bool) (*OpenAI, error) {
	if rawURL == "" {
		return nil, errors.New("the API base URL is required (MEMORS_OPENAI_URL), for example http://127.0.0.1:1234/v1")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("openai url %s is not an http or https URL", rawURL)
	}
	if !isLoopback(u) {
		if !allowRemote {
			return nil, fmt.Errorf("openai url %s is not loopback; pass --allow-remote to use it", rawURL)
		}
		if key != "" && u.Scheme != "https" {
			return nil, fmt.Errorf("openai url %s is not https; the API key is not sent to another machine in clear text", rawURL)
		}
	}
	if model == "" {
		return nil, errors.New("a model name is required (--model or MEMORS_OPENAI_MODEL)")
	}
	base := strings.TrimSuffix(strings.TrimRight(rawURL, "/"), "/chat/completions")
	return &OpenAI{URL: base, Model: model, Key: key, HTTP: &http.Client{Timeout: 5 * time.Minute}}, nil
}

// Name is the executor's name in reports and in the audit trail.
func (o *OpenAI) Name() string { return "openai/" + o.Model }

// WritePage asks the model for a page from the payload.
func (o *OpenAI) WritePage(ctx context.Context, p PagePayload) (Result, error) {
	return o.chat(ctx, pagePrompt(p))
}

// WriteTopic asks the model for a chapter page from its payload.
func (o *OpenAI) WriteTopic(ctx context.Context, p TopicPayload) (Result, error) {
	return o.chat(ctx, topicPrompt(p))
}

// WriteOverview asks the model for the overview page from the chapter pages.
func (o *OpenAI) WriteOverview(ctx context.Context, p OverviewPayload) (Result, error) {
	return o.chat(ctx, overviewPrompt(p))
}

// openAISchema is pageSchema in the strict form the API asks for.
var openAISchema = map[string]any{
	"type":                 "object",
	"properties":           map[string]any{"title": map[string]any{"type": "string"}, "content": map[string]any{"type": "string"}},
	"required":             []string{"title", "content"},
	"additionalProperties": false,
}

// The prompt names the reply's shape as well: some servers accept
// response_format and do not enforce it.
const openAIReply = "\n\nReply with one JSON object and nothing else: {\"title\": \"<the page title>\", \"content\": \"<the page in markdown>\"}."

// chat sends one prompt and reads back the title and content.
func (o *OpenAI) chat(ctx context.Context, prompt string) (Result, error) {
	body, _ := json.Marshal(map[string]any{
		"model":       o.Model,
		"stream":      false,
		"temperature": 0,
		"messages":    []map[string]string{{"role": "user", "content": prompt + openAIReply}},
		"response_format": map[string]any{
			"type":        "json_schema",
			"json_schema": map[string]any{"name": "page", "strict": true, "schema": openAISchema},
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.URL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if o.Key != "" {
		req.Header.Set("Authorization", "Bearer "+o.Key)
	}
	resp, err := o.HTTP.Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("openai: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return Result{}, fmt.Errorf("openai: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var env struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return Result{}, fmt.Errorf("openai: bad envelope: %w", err)
	}
	if len(env.Choices) == 0 {
		return Result{}, errors.New("openai: the reply has no choices")
	}
	var out ollamaOut
	if err := json.Unmarshal([]byte(jsonObject(env.Choices[0].Message.Content)), &out); err != nil {
		return Result{}, fmt.Errorf("openai: model did not return the requested JSON: %w", err)
	}
	if strings.TrimSpace(out.Content) == "" {
		return Result{}, errors.New("openai: empty page")
	}
	return Result{Title: out.Title, Content: out.Content, Reason: "written by " + o.Name()}, nil
}

// jsonObject cuts the reply down to its outermost JSON object: a server that
// does not enforce the schema may wrap the object in a code fence or put a
// thinking block before it.
func jsonObject(s string) string {
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j < i {
		return s
	}
	return s[i : j+1]
}
