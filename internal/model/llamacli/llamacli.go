// Package llamacli runs local inference by shelling out to llama.cpp's
// `llama-cli` binary one-shot, instead of talking to a long-lived server.
//
// Each Complete/CompleteStructured call spawns `llama-cli` with the model,
// a JSON-schema grammar constraint, and the flattened conversation, then
// parses the single JSON object the model prints to stdout. There is no
// daemon, no HTTP, and no warm process: the OS process *is* the request.
//
// Trade-off vs. the old `llamafile --server` path: every call pays the
// model-load cost. In exchange there is nothing to supervise, nothing
// bound to a socket, and nothing to leave running. The grammar constraint
// (`--json-schema`) is the same mechanism llama.cpp's server used, so the
// output contract is unchanged.
package llamacli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/CoreyRDean/intent/internal/model"
)

// Backend drives one-shot `llama-cli` inference.
type Backend struct {
	// BinaryPath is the resolved llama-cli executable. May be a bare
	// "llama-cli" if it's expected to be found on PATH at exec time.
	BinaryPath string
	// ModelPath is the absolute path to the .gguf to load.
	ModelPath string
	// ModelTag is cosmetic; it feeds the cache identity so switching
	// models invalidates cached proposals.
	ModelTag string
	// ContextSize maps to -c (0 = let llama.cpp use the model default).
	ContextSize int
	// GPULayers maps to -ngl (-1 = let llama.cpp decide).
	GPULayers int
	// ExtraArgs are appended verbatim, for power users / debugging.
	ExtraArgs []string
	// Timeout caps a single inference. 0 = no deadline beyond ctx.
	Timeout time.Duration
}

// New constructs a Backend for the given binary and model.
func New(binary, modelPath string) *Backend {
	if binary == "" {
		binary = "llama-cli"
	}
	return &Backend{
		BinaryPath: binary,
		ModelPath:  modelPath,
		GPULayers:  -1,
		Timeout:    5 * time.Minute,
	}
}

func (b *Backend) Name() string { return "llama-cli" }

func (b *Backend) CacheIdentity() string {
	return strings.Join([]string{b.Name(), b.ModelPath, b.ModelTag}, "|")
}

// Available verifies the binary resolves and the model file is present.
func (b *Backend) Available(ctx context.Context) error {
	if b.ModelPath == "" {
		return fmt.Errorf("llama-cli: no model path configured")
	}
	if _, err := exec.LookPath(b.BinaryPath); err != nil {
		return fmt.Errorf("llama-cli not found (%s): %w", b.BinaryPath, err)
	}
	return nil
}

// Complete runs inference constrained to the standard Response envelope.
func (b *Backend) Complete(ctx context.Context, in model.CompleteRequest) (*model.Response, error) {
	content, err := b.run(ctx, in.Messages, []byte(model.SchemaJSON), in.Temperature, in.MaxTokens, in.Seed)
	if err != nil {
		return nil, err
	}
	var out model.Response
	if err := json.Unmarshal([]byte(content), &out); err != nil {
		return nil, fmt.Errorf("model output not valid JSON: %w (got %q)", err, truncate(content, 200))
	}
	backfillRequiredFields(&out)
	if err := out.Validate(); err != nil {
		return nil, fmt.Errorf("model response failed schema: %w (got %q)", err, truncate(content, 400))
	}
	return &out, nil
}

// CompleteStructured implements model.StructuredBackend: the caller-
// supplied schema is enforced by llama.cpp's grammar, so the returned
// bytes are already schema-valid JSON.
func (b *Backend) CompleteStructured(ctx context.Context, in model.StructuredRequest) ([]byte, error) {
	if len(in.SchemaJSON) == 0 {
		return nil, fmt.Errorf("CompleteStructured: SchemaJSON is required")
	}
	content, err := b.run(ctx, in.Messages, in.SchemaJSON, in.Temperature, in.MaxTokens, in.Seed)
	if err != nil {
		return nil, err
	}
	var any json.RawMessage
	if err := json.Unmarshal([]byte(content), &any); err != nil {
		return nil, fmt.Errorf("structured output not valid JSON: %w (got %q)", err, truncate(content, 200))
	}
	return []byte(content), nil
}

// run spawns llama-cli once and returns the JSON object it produced.
func (b *Backend) run(ctx context.Context, messages []model.Message, schema []byte, temp float64, maxTok int, seed *int64) (string, error) {
	if b.ModelPath == "" {
		return "", fmt.Errorf("llama-cli: no model path configured")
	}
	system, prompt := flattenMessages(messages)

	if b.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, b.Timeout)
		defer cancel()
	}

	args := []string{
		"-m", b.ModelPath,
		// Conversation + single-turn: apply the model's chat template,
		// process exactly one user turn, then exit. This is the supported
		// scripting mode — no interactive loop, no hanging on stdin.
		"-cnv", "-st",
		"--no-display-prompt",
		"--json-schema", string(schema),
		"--temp", fmt.Sprintf("%g", temp),
	}
	if maxTok > 0 {
		args = append(args, "-n", fmt.Sprintf("%d", maxTok))
	}
	if seed != nil {
		args = append(args, "-s", fmt.Sprintf("%d", *seed))
	}
	if b.ContextSize > 0 {
		args = append(args, "-c", fmt.Sprintf("%d", b.ContextSize))
	}
	if b.GPULayers >= 0 {
		args = append(args, "-ngl", fmt.Sprintf("%d", b.GPULayers))
	}
	if system != "" {
		args = append(args, "-sys", system)
	}
	args = append(args, "-p", prompt)
	args = append(args, b.ExtraArgs...)

	cmd := exec.CommandContext(ctx, b.BinaryPath, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	// Give the child an empty stdin so conversation mode sees EOF and
	// never blocks waiting for a second turn.
	cmd.Stdin = bytes.NewReader(nil)

	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("llama-cli timed out after %s", b.Timeout)
		}
		return "", fmt.Errorf("llama-cli failed: %w (stderr: %s)", err, truncate(strings.TrimSpace(stderr.String()), 400))
	}

	// Generation goes to stdout; llama.cpp logs/timings go to stderr.
	// Extract the first balanced JSON object from stdout, falling back
	// to stderr in case a build routes the message there.
	if obj := extractJSONObject(stdout.String()); obj != "" {
		return obj, nil
	}
	if obj := extractJSONObject(stderr.String()); obj != "" {
		return obj, nil
	}
	return "", fmt.Errorf("llama-cli produced no JSON object (stdout: %q)", truncate(strings.TrimSpace(stdout.String()), 400))
}

// flattenMessages splits a conversation into a single system prompt and a
// single user-turn transcript. llama-cli takes one -sys and one -p, so
// multi-turn context (the engine's tool-call loop) is rendered as labeled
// text inside the user turn. The schema grammar still pins the output
// shape regardless of how the context is framed.
func flattenMessages(msgs []model.Message) (system, prompt string) {
	var sys []string
	var convo []string
	for _, m := range msgs {
		switch m.Role {
		case "system":
			sys = append(sys, m.Content)
		case "assistant":
			convo = append(convo, "Assistant (previous response):\n"+m.Content)
		case "tool":
			name := m.Name
			if name == "" {
				name = "tool"
			}
			convo = append(convo, fmt.Sprintf("Result of %s:\n%s", name, m.Content))
		default: // user and anything else
			convo = append(convo, m.Content)
		}
	}
	return strings.Join(sys, "\n\n"), strings.Join(convo, "\n\n")
}

// extractJSONObject returns the first balanced top-level {...} object in s,
// tolerating ```json fences, leading log noise, and trailing EOS markers
// that small local models and llama-cli sometimes emit around the payload.
func extractJSONObject(s string) string {
	s = stripFences(strings.TrimSpace(s))
	start := strings.IndexByte(s, '{')
	if start < 0 {
		return ""
	}
	depth := 0
	inStr := false
	esc := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inStr {
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[start : i+1]
			}
		}
	}
	return ""
}

// stripFences tolerates a model that wraps JSON in ```json ... ``` fences.
func stripFences(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	return strings.TrimSpace(s)
}

// backfillRequiredFields supplies sane defaults for fields small local
// models routinely omit despite the schema. We never invent the command
// itself; we only fill metadata the safety guard and TUI need. Mirrors
// the llamafile backend so behaviour is identical across local runtimes.
func backfillRequiredFields(r *model.Response) {
	if r == nil {
		return
	}
	if r.Description == "" {
		switch {
		case r.Command != "":
			r.Description = "Run: " + truncate(r.Command, 120)
		case r.Script != nil && r.Script.Body != "":
			first := strings.SplitN(r.Script.Body, "\n", 2)[0]
			r.Description = "Run script (" + r.Script.Interpreter + "): " + truncate(first, 100)
		case r.StdoutToUser != "":
			r.Description = "Print informational answer."
		case r.ToolCall != nil && r.ToolCall.Name != "":
			r.Description = "Gather context via " + r.ToolCall.Name + "."
		case r.ClarifyingQuestion != "":
			r.Description = "Ask the user a clarifying question."
		case r.RefusalReason != "":
			r.Description = "Refuse this request."
		default:
			r.Description = "(no description provided by model)"
		}
	}
	if r.Risk == "" {
		r.Risk = model.RiskSafe
	}
	if r.Approach == "" {
		switch {
		case r.Script != nil && r.Script.Body != "":
			r.Approach = model.ApproachScript
		case r.Command != "":
			r.Approach = model.ApproachCommand
		case r.ToolCall != nil && r.ToolCall.Name != "":
			r.Approach = model.ApproachToolCall
		case r.StdoutToUser != "":
			r.Approach = model.ApproachInform
		case r.ClarifyingQuestion != "":
			r.Approach = model.ApproachClarify
		case r.RefusalReason != "":
			r.Approach = model.ApproachRefuse
		}
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
