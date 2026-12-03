package compact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/foundry"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// ClaudeDefaultModel is the model, or on Microsoft Foundry the deployment
// name, used when neither --model nor MEMORS_CLAUDE_MODEL names one.
const ClaudeDefaultModel = "claude-opus-5-5"

// claudeMaxTokens leaves room for a long chapter and stays inside the time
// a request without streaming may take.
const claudeMaxTokens = 16000

// Claude is the optional executor that writes with a Claude model, through
// the Claude API (NewClaude) or through Microsoft Foundry (NewClaudeFoundry).
// Like the other executors it is used only by the CLI; the server never
// calls it. It always sends the items' passages and facts to another
// machine: naming it on the command line is the consent.
type Claude struct {
	Model    string // a model id, or on Foundry a deployment name
	messages anthropic.MessageService
	platform string // "claude" or "claude-foundry", the first half of Name
	fallback bool   // ask the API to re-serve a declined request on another model
}

// claudeFallbackModels are the models whose requests may carry the
// server-side fallback parameter.
var claudeFallbackModels = map[string]bool{
	"claude-fable-5-2":  true,
	"claude-fable-5-1":  true,
	"claude-opus-5-5":   true,
	"claude-opus-5":     true,
	"claude-sonnet-5-5": true,
}

// NewClaude returns the executor for the Claude API. The SDK finds the
// credential itself: ANTHROPIC_API_KEY, then ANTHROPIC_AUTH_TOKEN, then a
// profile saved by `ant auth login`. opts are for tests.
func NewClaude(model string, opts ...option.RequestOption) *Claude {
	if model == "" {
		model = ClaudeDefaultModel
	}
	client := anthropic.NewClient(opts...)
	return &Claude{Model: model, messages: client.Messages, platform: "claude", fallback: claudeFallbackModels[model]}
}

// NewClaudeFoundry returns the executor for Claude on Microsoft Foundry,
// signed in with an API key. model is the deployment name. Exactly one of
// resource (the name in https://<resource>.services.ai.azure.com/anthropic/)
// and baseURL names the endpoint. A first-party Anthropic credential is
// never sent to Foundry.
func NewClaudeFoundry(model, apiKey, resource, baseURL string, opts ...option.RequestOption) (*Claude, error) {
	switch {
	case apiKey == "":
		return nil, errors.New("a Foundry API key is required (ANTHROPIC_FOUNDRY_API_KEY)")
	case resource == "" && baseURL == "":
		return nil, errors.New("a Foundry endpoint is required: the resource name (ANTHROPIC_FOUNDRY_RESOURCE) or the base URL (ANTHROPIC_FOUNDRY_BASE_URL)")
	case resource != "" && baseURL != "":
		return nil, errors.New("set ANTHROPIC_FOUNDRY_RESOURCE or ANTHROPIC_FOUNDRY_BASE_URL, not both")
	}
	if model == "" {
		model = ClaudeDefaultModel
	}
	client, err := foundry.NewClient(foundry.ClientConfig{APIKey: apiKey, Resource: resource, BaseURL: baseURL}, opts...)
	if err != nil {
		return nil, err
	}
	// Foundry has no server-side fallback.
	return &Claude{Model: model, messages: client.Messages, platform: "claude-foundry"}, nil
}

// Name is the executor's name in reports and in the audit trail.
func (c *Claude) Name() string { return c.platform + "/" + c.Model }

// WritePage asks the model for a page from the payload.
func (c *Claude) WritePage(ctx context.Context, p PagePayload) (Result, error) {
	return c.chat(ctx, pagePrompt(p))
}

// WriteTopic asks the model for a chapter page from its payload.
func (c *Claude) WriteTopic(ctx context.Context, p TopicPayload) (Result, error) {
	return c.chat(ctx, topicPrompt(p))
}

// WriteOverview asks the model for the overview page from the chapter pages.
func (c *Claude) WriteOverview(ctx context.Context, p OverviewPayload) (Result, error) {
	return c.chat(ctx, overviewPrompt(p))
}

// chat sends one prompt and reads back the title and content. The request
// names no sampling, thinking or effort setting: the model is the user's
// choice, and each of those is refused by some models.
func (c *Claude) chat(ctx context.Context, prompt string) (Result, error) {
	params := anthropic.MessageNewParams{
		Model:     c.Model,
		MaxTokens: claudeMaxTokens,
		Messages: []anthropic.MessageParam{
			anthropic.NewUserMessage(anthropic.NewTextBlock(prompt)),
		},
		// The same schema as the OpenAI executor: both ask for strict objects.
		OutputConfig: anthropic.OutputConfigParam{
			Format: anthropic.JSONOutputFormatParam{Schema: openAISchema},
		},
	}
	var opts []option.RequestOption
	if c.fallback {
		opts = append(opts,
			option.WithHeaderAdd("anthropic-beta", string(anthropic.AnthropicBetaServerSideFallback2026_07_01)),
			option.WithJSONSet("fallbacks", "default"),
		)
	}
	msg, err := c.messages.New(ctx, params, opts...)
	if err != nil {
		return Result{}, c.explain(err)
	}
	switch msg.StopReason {
	case anthropic.StopReasonRefusal:
		if cat := string(msg.StopDetails.Category); cat != "" {
			return Result{}, fmt.Errorf("%s: the model declined to write this item (category %s)", c.platform, cat)
		}
		return Result{}, fmt.Errorf("%s: the model declined to write this item", c.platform)
	case anthropic.StopReasonMaxTokens:
		return Result{}, fmt.Errorf("%s: the page was cut off at %d output tokens", c.platform, claudeMaxTokens)
	}
	var text strings.Builder
	for _, block := range msg.Content {
		if b, ok := block.AsAny().(anthropic.TextBlock); ok {
			text.WriteString(b.Text)
		}
	}
	var out ollamaOut
	if err := json.Unmarshal([]byte(jsonObject(text.String())), &out); err != nil {
		return Result{}, fmt.Errorf("%s: model did not return the requested JSON: %w", c.platform, err)
	}
	if strings.TrimSpace(out.Content) == "" {
		return Result{}, fmt.Errorf("%s: empty page", c.platform)
	}
	return Result{Title: out.Title, Content: out.Content, Reason: "written by " + c.Name()}, nil
}

// explain adds what to check to the API errors a wrong set-up produces.
func (c *Claude) explain(err error) error {
	var apiErr *anthropic.Error
	if !errors.As(err, &apiErr) {
		return fmt.Errorf("%s: %w", c.platform, err)
	}
	hint := ""
	switch apiErr.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		hint = "check ANTHROPIC_API_KEY, or sign in with `ant auth login`"
		if c.platform == "claude-foundry" {
			hint = "check ANTHROPIC_FOUNDRY_API_KEY and that it belongs to this resource"
		}
	case http.StatusNotFound:
		hint = fmt.Sprintf("check the model name %q (--model or MEMORS_CLAUDE_MODEL)", c.Model)
		if c.platform == "claude-foundry" {
			hint = fmt.Sprintf("check that the resource has a deployment named %q (--model or MEMORS_CLAUDE_MODEL)", c.Model)
		}
	case http.StatusTooManyRequests:
		hint = "rate limited; run the command again later"
	}
	if hint == "" {
		return fmt.Errorf("%s: %w", c.platform, err)
	}
	return fmt.Errorf("%s: %w (%s)", c.platform, err, hint)
}
