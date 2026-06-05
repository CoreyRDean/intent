package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/CoreyRDean/intent/internal/config"
	"github.com/CoreyRDean/intent/internal/models"
	intentruntime "github.com/CoreyRDean/intent/internal/runtime"
	"github.com/CoreyRDean/intent/internal/state"
	"github.com/CoreyRDean/intent/internal/tui"
)

// ensureBackendReady is the self-healing precondition for any subcommand
// that wants to talk to the local model. Local inference runs llama.cpp's
// `llama-cli` one-shot — there is no daemon to start — so "ready" means:
//
//  1. The llama-cli runtime is installed (via the system package manager).
//  2. The selected GGUF model is downloaded.
//
// If either is missing:
//   - interactive TTY: ask permission, then install/download.
//   - non-interactive: fail with a clear, copyable command that fixes it.
//
// Returns true if the call site should proceed, false if it should bail
// out (we already printed the failure reason).
//
// Backend-name guard: this only fires for the local llama-cli backend.
// Users on `openai`, `ollama`, `llamafile-network`, or `mock` get no
// prompts and no install attempts — we're not their package manager.
func ensureBackendReady(ctx context.Context, dirs state.Dirs, cfg *config.Config) bool {
	if !isLocalBackend(cfg.Backend) {
		return true
	}

	rt := intentruntime.New(dirs.Cache)
	// Resolve the *selected* model through the catalog so self-healing
	// downloads the right thing when the user has switched to a custom
	// HF repo or a non-default built-in.
	cat := loadCatalog(dirs.State)
	id := cfg.Model
	if id == "" {
		id = models.DefaultID
	}
	selected := cat.Get(id)
	if selected == nil {
		selected = cat.Default()
	}
	haveRuntime := rt.HaveLlamaRuntime()
	haveModel := selected != nil && rt.HaveModel(models.ModelFilename(selected))
	if haveRuntime && haveModel {
		return true
	}

	interactive := tui.IsTTY(os.Stdin) && tui.IsTTY(os.Stderr)
	if !interactive {
		fmt.Fprintln(os.Stderr, "intent: local model isn't ready yet.")
		if !haveRuntime {
			fmt.Fprintln(os.Stderr, "  missing runtime: llama.cpp (llama-server)")
		}
		if !haveModel && selected != nil {
			fmt.Fprintf(os.Stderr, "  missing model:   %s (~%d MB)\n", selected.ID, selected.SizeMB)
		}
		fmt.Fprintln(os.Stderr, "  run: i model pull")
		return false
	}

	fmt.Fprintln(os.Stderr, "intent: the local model isn't ready yet.")
	if !haveRuntime {
		fmt.Fprintln(os.Stderr, "  missing runtime: llama.cpp (llama-server)")
	}
	if !haveModel && selected != nil {
		fmt.Fprintf(os.Stderr, "  missing model:   %s (~%d MB)\n", selected.ID, selected.SizeMB)
	}
	if !confirmYes("Set up now?") {
		fmt.Fprintln(os.Stderr, "intent: skipped. Run `i model pull` later.")
		return false
	}

	if !haveRuntime {
		fmt.Fprintln(os.Stderr, "installing llama.cpp...")
		if err := rt.EnsureLlamaRuntime(ctx, func(s string) { fmt.Fprintln(os.Stderr, "  "+s) }); err != nil {
			errf("runtime: %v", err)
			return false
		}
	}
	if !haveModel && selected != nil {
		fmt.Fprintf(os.Stderr, "downloading model (~%d MB)...\n", selected.SizeMB)
		mi := intentruntime.FromCatalog(selected)
		if err := rt.EnsureModel(ctx, mi, progressCB("model")); err != nil {
			fmt.Fprintln(os.Stderr)
			errf("model: %v", err)
			return false
		}
		fmt.Fprintln(os.Stderr)
	}

	if !rt.HaveLlamaRuntime() {
		fmt.Fprintln(os.Stderr, "intent: llama.cpp still not available; falling back to mock.")
		return false
	}
	return true
}

// cfgModelFile turns the configured model tag into a GGUF filename,
// consulting the catalog (built-in + custom) so the mapping stays in
// lockstep with what `i model use` actually wrote. Falls back to the
// legacy best-effort "tag + .gguf" for bare config tags that don't
// resolve, since older configs may predate the catalog.
func cfgModelFile(cfg *config.Config) string {
	tag := cfg.Model
	if tag == "" {
		return intentruntime.DefaultModel.File
	}
	if filepath.Ext(tag) == ".gguf" {
		return tag
	}
	return tag + ".gguf"
}

// selectedModelFile resolves the configured model via the catalog
// (built-in + custom sidecar at stateDir) and returns its GGUF
// filename. Prefers this over cfgModelFile when a state dir is
// available: the sidecar lets us find custom HF files whose names
// don't match their catalog ID.
func selectedModelFile(stateDir string, cfg *config.Config) string {
	cat := loadCatalog(stateDir)
	id := cfg.Model
	if id == "" {
		id = models.DefaultID
	}
	if m := cat.Get(id); m != nil {
		return models.ModelFilename(m)
	}
	return cfgModelFile(cfg)
}

// confirmYes reads a Y/n answer from stdin, defaulting to yes.
// Returns false on EOF or anything starting with 'n'.
func confirmYes(prompt string) bool {
	fmt.Fprintf(os.Stderr, "  %s [Y/n] ", prompt)
	r := bufio.NewReader(os.Stdin)
	line, err := r.ReadString('\n')
	if err != nil {
		return false
	}
	line = strings.TrimSpace(strings.ToLower(line))
	return line == "" || line == "y" || line == "yes"
}
