package cli

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/CoreyRDean/intent/internal/config"
	"github.com/CoreyRDean/intent/internal/model"
	"github.com/CoreyRDean/intent/internal/model/llamacli"
	"github.com/CoreyRDean/intent/internal/model/llamafile"
	"github.com/CoreyRDean/intent/internal/model/llamaserver"
	"github.com/CoreyRDean/intent/internal/model/mock"
	intentruntime "github.com/CoreyRDean/intent/internal/runtime"
	"github.com/CoreyRDean/intent/internal/state"
	"github.com/CoreyRDean/intent/internal/verbose"
)

// buildBackend resolves the configured backend name to a model.Backend.
// The second return value is true only when the requested backend was
// unavailable and we silently fell back to the mock — callers use this to
// surface a per-invocation warning so users aren't left confused.
//
// Backends: mock; llama-cli (local one-shot llama.cpp subprocess, also
// reachable under the legacy alias "llamafile-local"); llamafile-network,
// ollama, and openai (all OpenAI-compatible HTTP). The JSON-schema grammar
// constraint is the same across all of them; they differ only in transport
// (local subprocess vs. HTTP endpoint + auth header).
func buildBackend(name string, cfg *config.Config, modelOverride string) (model.Backend, bool, error) {
	if v := os.Getenv("INTENT_FORCE_BACKEND"); v != "" {
		name = v
	}
	switch name {
	case "mock":
		return mock.New(), false, nil
	case "llama-cli", "llamafile-local":
		// Local inference runs llama.cpp. Preferred: a request-scoped
		// `llama-server` child held warm for the whole invocation —
		// native multi-turn messages (no flattening) and no per-step
		// model reload across the tool-call loop. Fallback: one-shot
		// `llama-cli` when the server binary isn't present. If neither
		// the runtime nor the model is installed, fall back to the mock
		// so `i hello` doesn't hard-fail for a brand-new install —
		// ensureBackendReady / `i doctor` guide the fix.
		// ("llamafile-local" is kept as a back-compat alias for configs
		// written before the switch to llama.cpp.)
		dirs, err := state.Resolve()
		if err != nil {
			return nil, false, err
		}
		rt := intentruntime.New(dirs.Cache)
		modelPath := rt.ModelPath(selectedModelFile(dirs.State, cfg))
		if !fileExists(modelPath) {
			return mock.New(), true, nil
		}
		tag := cfg.Model
		if modelOverride != "" {
			tag = modelOverride
		}
		ctxTokens := 0
		if m := loadCatalog(dirs.State).Get(cfg.Model); m != nil {
			ctxTokens = m.ContextTokens
		}
		switch {
		case rt.HaveLlamaServer():
			b := llamaserver.New(rt.LlamaServerPath(), modelPath)
			b.ModelTag = tag
			b.ContextSize = ctxTokens
			return b, false, nil
		case rt.HaveLlamaCLI():
			b := llamacli.New(rt.LlamaCLIPath(), modelPath)
			b.ModelTag = tag
			b.ContextSize = ctxTokens
			return b, false, nil
		default:
			return mock.New(), true, nil
		}
	case "llamafile-network":
		ep := os.Getenv("INTENT_LLAMAFILE_ENDPOINT")
		if ep == "" {
			ep = cfg.Raw["backends.llamafile-network.endpoint"]
		}
		if ep == "" {
			ep = "http://127.0.0.1:8080"
		}
		b := llamafile.New(ep)
		if modelOverride != "" {
			b.ModelTag = modelOverride
		}
		return b, false, nil
	case "ollama":
		ep := cfg.Raw["backends.ollama.endpoint"]
		if ep == "" {
			ep = "http://127.0.0.1:11434/v1"
		}
		b := llamafile.New(ep)
		if modelOverride != "" {
			b.ModelTag = modelOverride
		} else if v := cfg.Raw["backends.ollama.model"]; v != "" {
			b.ModelTag = v
		}
		return b, false, nil
	case "openai":
		ep := cfg.Raw["backends.openai.base_url"]
		if ep == "" {
			ep = "https://api.openai.com/v1"
		}
		b := llamafile.New(ep)
		if v := cfg.Raw["backends.openai.api_key_env"]; v != "" {
			b.APIKey = os.Getenv(v)
		} else {
			b.APIKey = os.Getenv("OPENAI_API_KEY")
		}
		if modelOverride != "" {
			b.ModelTag = modelOverride
		} else if v := cfg.Raw["backends.openai.model"]; v != "" {
			b.ModelTag = v
		} else {
			b.ModelTag = "gpt-4o-mini"
		}
		return b, false, nil
	default:
		return nil, false, fmt.Errorf("unknown backend: %q", name)
	}
}

// buildBackendCtx is the ctx-aware variant used by commands that want
// verbose logging to cover model I/O. It wraps the chosen backend in a
// verbose.Backend decorator if a verbose.Logger is present on ctx.
// The wrapper preserves StructuredBackend capability so `i report`'s
// capability type-assertion still succeeds through it.
func buildBackendCtx(ctx context.Context, name string, cfg *config.Config, modelOverride string) (model.Backend, bool, error) {
	be, fb, err := buildBackend(name, cfg, modelOverride)
	if err != nil {
		return be, fb, err
	}
	if l := verbose.FromContext(ctx); l.Enabled() {
		l.Section("backend resolved")
		l.KV("name", be.Name())
		if b, ok := be.(*llamafile.Backend); ok {
			l.KV("endpoint", b.Endpoint)
			l.KV("model_tag", b.ModelTag)
		}
		if b, ok := be.(*llamacli.Backend); ok {
			l.KV("binary", b.BinaryPath)
			l.KV("model_path", b.ModelPath)
			l.KV("model_tag", b.ModelTag)
		}
		if b, ok := be.(*llamaserver.Backend); ok {
			l.KV("binary", b.BinaryPath)
			l.KV("model_path", b.ModelPath)
			l.KV("model_tag", b.ModelTag)
		}
		be = verbose.Backend(l, be)
	}
	return be, fb, nil
}

// printMockFallbackBanner writes a one-line stderr notice when the real backend
// was unavailable and we fell back to mock. Safe to call on every invocation —
// it is a no-op when isFallback is false.
func printMockFallbackBanner(isFallback bool) {
	if !isFallback {
		return
	}
	fmt.Fprintln(os.Stderr, "[MOCK] real backend unavailable — responses are simulated. Run 'i doctor' or 'i model pull' to fix.")
}

// isLocalBackend reports whether a backend name uses the local llama-cli
// runtime (and therefore wants the runtime/model self-healing in
// ensureBackendReady). The empty string means "use the configured
// default", which is llama-cli. "llamafile-local" is the back-compat
// alias for configs predating the switch.
func isLocalBackend(name string) bool {
	switch name {
	case "", "llama-cli", "llamafile-local":
		return true
	default:
		return false
	}
}

// isMockBackend reports whether b is the mock backend (by name).
// Used by subcommands that cannot function usefully with mock output.
func isMockBackend(b model.Backend) bool {
	return b.Name() == "mock"
}

// fileExists reports whether path exists and is a regular file.
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// closeBackend tears down any resources a backend holds — notably the
// llama-server co-process, which must be killed when the invocation ends.
// Safe to defer on every backend; a no-op for stateless ones. The verbose
// wrapper forwards Close to its inner backend.
func closeBackend(be model.Backend) {
	if c, ok := be.(io.Closer); ok {
		_ = c.Close()
	}
}
