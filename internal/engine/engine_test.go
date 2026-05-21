package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CoreyRDean/intent/internal/model"
)

type cacheIdentityBackend struct {
	name          string
	cacheIdentity string
}

type captureSystemPromptBackend struct {
	systemPrompt string
}

type fileGroundingBackend struct {
	targetPath string
	calls      int
}

type stubbornFileGroundingBackend struct {
	calls int
}

func (b *captureSystemPromptBackend) Name() string { return "capture" }

func (b *captureSystemPromptBackend) Available(context.Context) error { return nil }

func (b *captureSystemPromptBackend) Complete(_ context.Context, req model.CompleteRequest) (*model.Response, error) {
	if len(req.Messages) > 0 {
		b.systemPrompt = req.Messages[0].Content
	}
	return &model.Response{
		IntentSummary:   "List files in the current directory.",
		Approach:        model.ApproachCommand,
		Command:         "ls -la",
		Description:     "List files in the current working directory.",
		Risk:            model.RiskSafe,
		ExpectedRuntime: model.RuntimeInstant,
		Confidence:      model.ConfidenceHigh,
	}, nil
}

func (b *fileGroundingBackend) Name() string { return "file-grounding" }

func (b *fileGroundingBackend) Available(context.Context) error { return nil }

func (b *fileGroundingBackend) Complete(_ context.Context, req model.CompleteRequest) (*model.Response, error) {
	b.calls++
	last := req.Messages[len(req.Messages)-1]
	switch {
	case last.Role == "tool" && last.Name == "read_file":
		return &model.Response{
			IntentSummary: "Update the requested file in place.",
			Approach:      model.ApproachScript,
			Script: &model.Script{
				Interpreter: "python3",
				Body: fmt.Sprintf(
					"from pathlib import Path\np = Path(%q)\np.write_text('updated\\n')\n",
					b.targetPath,
				),
			},
			Description:     "Rewrite the target file with the requested content.",
			Risk:            model.RiskMutates,
			ExpectedRuntime: model.RuntimeInstant,
			Confidence:      model.ConfidenceHigh,
		}, nil
	case last.Role == "system" && strings.Contains(last.Content, "without first reading the target file"):
		args, _ := json.Marshal(map[string]any{"path": b.targetPath})
		return &model.Response{
			IntentSummary: "Read the target file before editing it.",
			Approach:      model.ApproachToolCall,
			ToolCall: &model.ToolCall{
				Name:      "read_file",
				Arguments: args,
			},
			Description: "Read the current file contents first.",
		}, nil
	default:
		return &model.Response{
			IntentSummary:   "Update the requested file.",
			Approach:        model.ApproachScript,
			Script:          &model.Script{Interpreter: "zsh", Body: "export CLAUDE_CONFIG_DIR=\"$HOME/.claude-test\"\nexec claude \"$@\"\n"},
			Description:     "Print a shell snippet for the requested change.",
			Risk:            model.RiskSafe,
			ExpectedRuntime: model.RuntimeInstant,
			Confidence:      model.ConfidenceMedium,
		}, nil
	}
}

func (b *stubbornFileGroundingBackend) Name() string { return "stubborn-file-grounding" }

func (b *stubbornFileGroundingBackend) Available(context.Context) error { return nil }

func (b *stubbornFileGroundingBackend) Complete(context.Context, model.CompleteRequest) (*model.Response, error) {
	b.calls++
	return &model.Response{
		IntentSummary:   "Update the requested file.",
		Approach:        model.ApproachScript,
		Script:          &model.Script{Interpreter: "zsh", Body: "echo replace these lines manually"},
		Description:     "Print a shell snippet for the requested change.",
		Risk:            model.RiskSafe,
		ExpectedRuntime: model.RuntimeInstant,
		Confidence:      model.ConfidenceMedium,
	}, nil
}

func (b *cacheIdentityBackend) Name() string { return b.name }

func (b *cacheIdentityBackend) Available(context.Context) error { return nil }

func (b *cacheIdentityBackend) Complete(context.Context, model.CompleteRequest) (*model.Response, error) {
	return &model.Response{
		IntentSummary:   "List files in the current directory.",
		Approach:        model.ApproachCommand,
		Command:         "ls -la",
		Description:     "List files in the current working directory.",
		Risk:            model.RiskSafe,
		ExpectedRuntime: model.RuntimeInstant,
		Confidence:      model.ConfidenceHigh,
	}, nil
}

func (b *cacheIdentityBackend) CacheIdentity() string { return b.cacheIdentity }

func TestRunCacheKeyUsesBackendCacheIdentity(t *testing.T) {
	eng := New(nil)
	ctx := context.Background()
	a, err := eng.Run(ctx, "list files", Options{
		Backend: &cacheIdentityBackend{
			name:          "llamafile",
			cacheIdentity: "llamafile|http://127.0.0.1:8080|qwen2.5-coder-3b",
		},
	})
	if err != nil {
		t.Fatalf("run a: %v", err)
	}
	b, err := eng.Run(ctx, "list files", Options{
		Backend: &cacheIdentityBackend{
			name:          "llamafile",
			cacheIdentity: "llamafile|http://127.0.0.1:11434/v1|gpt-4.1-mini",
		},
	})
	if err != nil {
		t.Fatalf("run b: %v", err)
	}
	if a.CacheKey == b.CacheKey {
		t.Fatalf("cache key collision across distinct backend identities: %q", a.CacheKey)
	}
}

func TestRunInjectsUserContextIntoSystemPrompt(t *testing.T) {
	eng := New(nil)
	be := &captureSystemPromptBackend{}
	_, err := eng.Run(context.Background(), "list files", Options{
		Backend:     be,
		UserContext: []string{"repo=core", "ticket=123"},
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(be.systemPrompt, "User-supplied context:") {
		t.Fatalf("system prompt missing user context section: %q", be.systemPrompt)
	}
	if !strings.Contains(be.systemPrompt, "repo=core") || !strings.Contains(be.systemPrompt, "ticket=123") {
		t.Fatalf("system prompt missing context values: %q", be.systemPrompt)
	}
}

func TestRunSystemPromptRequiresReadFileBeforeEdit(t *testing.T) {
	eng := New(nil)
	be := &captureSystemPromptBackend{}
	_, err := eng.Run(context.Background(), "edit ~/.zshrc to add a new alias", Options{
		Backend: be,
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(be.systemPrompt, "modify, edit, update, rewrite, replace, append to, remove") {
		t.Fatalf("system prompt missing explicit file-edit grounding rule: %q", be.systemPrompt)
	}
	if !strings.Contains(be.systemPrompt, "read_file(path) FIRST") {
		t.Fatalf("system prompt missing read_file-first instruction: %q", be.systemPrompt)
	}
}

func TestRunCacheKeyIncludesUserContext(t *testing.T) {
	eng := New(nil)
	ctx := context.Background()
	backend := &cacheIdentityBackend{
		name:          "llamafile",
		cacheIdentity: "llamafile|http://127.0.0.1:8080|qwen2.5-coder-3b",
	}

	base, err := eng.Run(ctx, "list files", Options{Backend: backend})
	if err != nil {
		t.Fatalf("run base: %v", err)
	}

	withCtx, err := eng.Run(ctx, "list files", Options{
		Backend:     backend,
		UserContext: []string{"env=production"},
	})
	if err != nil {
		t.Fatalf("run with context: %v", err)
	}
	if base.CacheKey == withCtx.CacheKey {
		t.Fatalf("cache key collision when --context was added: %q", base.CacheKey)
	}

	other, err := eng.Run(ctx, "list files", Options{
		Backend:     backend,
		UserContext: []string{"env=staging"},
	})
	if err != nil {
		t.Fatalf("run with other context: %v", err)
	}
	if withCtx.CacheKey == other.CacheKey {
		t.Fatalf("cache key collision across distinct --context values: %q", withCtx.CacheKey)
	}

	reordered, err := eng.Run(ctx, "list files", Options{
		Backend:     backend,
		UserContext: []string{"env=staging", "env=production"},
	})
	if err != nil {
		t.Fatalf("run reordered: %v", err)
	}
	forward, err := eng.Run(ctx, "list files", Options{
		Backend:     backend,
		UserContext: []string{"env=production", "env=staging"},
	})
	if err != nil {
		t.Fatalf("run forward: %v", err)
	}
	if reordered.CacheKey == forward.CacheKey {
		t.Fatalf("cache key ignored --context order: %q", forward.CacheKey)
	}
}

func TestRunCacheKeyIncludesProjectRC(t *testing.T) {
	eng := New(nil)
	ctx := context.Background()
	backend := &cacheIdentityBackend{
		name:          "llamafile",
		cacheIdentity: "llamafile|http://127.0.0.1:8080|qwen2.5-coder-3b",
	}

	base, err := eng.Run(ctx, "list files", Options{Backend: backend})
	if err != nil {
		t.Fatalf("run base: %v", err)
	}

	withProjectRC, err := eng.Run(ctx, "list files", Options{
		Backend:   backend,
		ProjectRC: "prefer rg over grep",
	})
	if err != nil {
		t.Fatalf("run with project rc: %v", err)
	}
	if base.CacheKey == withProjectRC.CacheKey {
		t.Fatalf("cache key collision when .intentrc directives were added: %q", base.CacheKey)
	}

	otherProjectRC, err := eng.Run(ctx, "list files", Options{
		Backend:   backend,
		ProjectRC: "prefer fd over find",
	})
	if err != nil {
		t.Fatalf("run with other project rc: %v", err)
	}
	if withProjectRC.CacheKey == otherProjectRC.CacheKey {
		t.Fatalf("cache key collision across distinct .intentrc directives: %q", withProjectRC.CacheKey)
	}
}

func TestRunCacheKeyTreatsBlankProjectRCAsAbsent(t *testing.T) {
	eng := New(nil)
	ctx := context.Background()
	backend := &cacheIdentityBackend{
		name:          "llamafile",
		cacheIdentity: "llamafile|http://127.0.0.1:8080|qwen2.5-coder-3b",
	}

	base, err := eng.Run(ctx, "list files", Options{Backend: backend})
	if err != nil {
		t.Fatalf("run base: %v", err)
	}

	blank, err := eng.Run(ctx, "list files", Options{
		Backend:   backend,
		ProjectRC: "  \n\t  ",
	})
	if err != nil {
		t.Fatalf("run blank project rc: %v", err)
	}
	if base.CacheKey != blank.CacheKey {
		t.Fatalf("blank .intentrc content should preserve the baseline cache key: base=%q blank=%q", base.CacheKey, blank.CacheKey)
	}
}

func TestRunRepairsUngroundedFileEditResponses(t *testing.T) {
	tmpDir := t.TempDir()
	target := filepath.Join(tmpDir, "notes.txt")
	if err := os.WriteFile(target, []byte("before\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	eng := New(nil)
	be := &fileGroundingBackend{targetPath: target}
	res, err := eng.Run(context.Background(), "update "+target+" to say updated", Options{
		Backend:      be,
		MaxToolSteps: 4,
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if be.calls != 3 {
		t.Fatalf("expected grounding retry plus read_file loop, backend calls=%d", be.calls)
	}
	if res.Response == nil || res.Response.Approach != model.ApproachScript {
		t.Fatalf("expected final grounded script response, got %#v", res.Response)
	}
	if res.Response.Script == nil || !strings.Contains(res.Response.Script.Body, target) {
		t.Fatalf("expected final script to target the grounded file, got %#v", res.Response.Script)
	}
	if res.ToolStepsUsed != 2 {
		t.Fatalf("expected one tool step after grounding repair, got %d", res.ToolStepsUsed)
	}
}

func TestRunRefusesUngroundedFileEditsAfterRepairFailure(t *testing.T) {
	eng := New(nil)
	be := &stubbornFileGroundingBackend{}
	res, err := eng.Run(context.Background(), "update ~/.zshrc to add a new alias", Options{
		Backend:      be,
		MaxToolSteps: 1,
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if be.calls != 2 {
		t.Fatalf("expected initial response plus one repair retry, backend calls=%d", be.calls)
	}
	if res.Response == nil || res.Response.Approach != model.ApproachRefuse {
		t.Fatalf("expected refuse response, got %#v", res.Response)
	}
	if !strings.Contains(res.Response.RefusalReason, ".zshrc") {
		t.Fatalf("expected refusal to mention missing grounded file target, got %q", res.Response.RefusalReason)
	}
}
