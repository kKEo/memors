package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// compact --model names the executor's model, in place of the executor's
// environment variable. The knowledge base is empty, so no executor is called.
func TestCompactModelFlag(t *testing.T) {
	t.Setenv("MEMORS_HOME", t.TempDir())
	t.Setenv("MEMORS_OLLAMA_MODEL", "")
	t.Setenv("MEMORS_OPENAI_MODEL", "")
	t.Setenv("MEMORS_OPENAI_URL", "http://127.0.0.1:1/v1")
	cases := []struct {
		name    string
		args    []string
		wantErr string // empty: exit code 0
	}{
		{"model without an executor", []string{"compact", "--model", "m"}, "--model needs --executor"},
		{"ollama without a model", []string{"compact", "--executor", "ollama"}, "--model or MEMORS_OLLAMA_MODEL"},
		{"ollama with --model", []string{"compact", "--executor", "ollama", "--model", "m"}, ""},
		{"openai without a model", []string{"compact", "--executor", "openai"}, "--model or MEMORS_OPENAI_MODEL"},
		{"openai with --model", []string{"compact", "--executor", "openai", "--model", "m"}, ""},
		{"claude-foundry with --model still needs a key", []string{"compact", "--executor", "claude-foundry", "--model", "m"}, "ANTHROPIC_FOUNDRY_API_KEY"},
	}
	t.Setenv("ANTHROPIC_FOUNDRY_API_KEY", "")
	for _, tc := range cases {
		var out, errOut bytes.Buffer
		code := Main(context.Background(), "test", tc.args, &out, &errOut)
		switch {
		case tc.wantErr == "" && code != 0:
			t.Errorf("%s: exit %d: %s", tc.name, code, errOut.String())
		case tc.wantErr != "" && (code == 0 || !strings.Contains(errOut.String(), tc.wantErr)):
			t.Errorf("%s: exit %d, stderr %q, want an error containing %q", tc.name, code, errOut.String(), tc.wantErr)
		}
	}
}
