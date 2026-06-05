package llamacli

import (
	"testing"

	"github.com/CoreyRDean/intent/internal/model"
)

func TestExtractJSONObject(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain object", `{"a":1}`, `{"a":1}`},
		{"leading log noise", "loading model...\nllama_init\n{\"a\":1}\n", `{"a":1}`},
		{"trailing eos marker", `{"a":1} [end of text]`, `{"a":1}`},
		{"code fence", "```json\n{\"a\":1}\n```", `{"a":1}`},
		{"nested braces", `{"a":{"b":2},"c":3}`, `{"a":{"b":2},"c":3}`},
		{"brace inside string", `{"a":"}{","b":1}`, `{"a":"}{","b":1}`},
		{"escaped quote in string", `{"a":"he said \"hi\"","b":1}`, `{"a":"he said \"hi\"","b":1}`},
		{"no object", `just text`, ``},
		{"trailing garbage after object", `{"a":1}garbage{`, `{"a":1}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := extractJSONObject(tt.in); got != tt.want {
				t.Errorf("extractJSONObject(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestFlattenMessages(t *testing.T) {
	msgs := []model.Message{
		{Role: "system", Content: "you are a shell"},
		{Role: "system", Content: "be terse"},
		{Role: "user", Content: "list files"},
		{Role: "assistant", Content: `{"approach":"tool_call"}`},
		{Role: "tool", Name: "list_dir", Content: `{"files":["a","b"]}`},
	}
	system, prompt := flattenMessages(msgs)

	if system != "you are a shell\n\nbe terse" {
		t.Fatalf("system = %q", system)
	}
	for _, want := range []string{"list files", "Assistant (previous response)", "Result of list_dir"} {
		if !contains(prompt, want) {
			t.Errorf("prompt missing %q; got %q", want, prompt)
		}
	}
}

func TestFlattenMessages_UnnamedTool(t *testing.T) {
	_, prompt := flattenMessages([]model.Message{
		{Role: "tool", Content: "result"},
	})
	if !contains(prompt, "Result of tool:") {
		t.Fatalf("expected default tool label, got %q", prompt)
	}
}

func TestCacheIdentity_DistinctPerModel(t *testing.T) {
	a := New("llama-cli", "/cache/models/a.gguf")
	b := New("llama-cli", "/cache/models/b.gguf")
	if a.CacheIdentity() == b.CacheIdentity() {
		t.Fatal("different models should yield different cache identities")
	}
	if a.Name() != "llama-cli" {
		t.Fatalf("Name() = %q", a.Name())
	}
}

func contains(haystack, needle string) bool {
	return len(needle) == 0 || (len(haystack) >= len(needle) && indexOf(haystack, needle) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
