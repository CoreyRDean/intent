package runtime

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// llama.cpp ships several frontends; intent uses two:
//
//   - llama-server: a request-scoped child process that holds the model
//     warm for the duration of one `intent` invocation and speaks the
//     OpenAI-compatible HTTP API (native multi-turn messages + grammar).
//     This is the preferred local backend.
//   - llama-cli: a one-shot fallback used when llama-server isn't present.
//
// Both come from the same package (`brew install llama.cpp`), so the
// installer ensures the package and the resolvers find whichever binaries
// landed on PATH (or in a known Homebrew prefix).
const (
	LlamaServerBinary = "llama-server"
	LlamaCLIBinary    = "llama-cli"
)

// binaryCandidates lists well-known absolute locations to check when a
// llama.cpp binary isn't on PATH — chiefly the Homebrew prefixes on macOS
// and Linux, where `brew install llama.cpp` drops the binaries.
func binaryCandidates(bin string) []string {
	paths := []string{
		"/opt/homebrew/bin/" + bin,              // Apple Silicon brew
		"/usr/local/bin/" + bin,                 // Intel mac / manual
		"/home/linuxbrew/.linuxbrew/bin/" + bin, // shared linuxbrew
	}
	if home := os.Getenv("HOME"); home != "" {
		paths = append(paths, filepath.Join(home, ".linuxbrew", "bin", bin))
	}
	return paths
}

// isExecutable reports whether path exists and has an executable bit set.
func isExecutable(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return !info.IsDir() && info.Mode()&0o111 != 0
}

// resolveBinary returns a usable path for bin: PATH first, then known
// install locations. Falls back to the bare name so callers still get a
// value to hand exec (which re-resolves via PATH) when nothing is found.
func resolveBinary(bin string) string {
	if p, err := exec.LookPath(bin); err == nil {
		return p
	}
	for _, p := range binaryCandidates(bin) {
		if isExecutable(p) {
			return p
		}
	}
	return bin
}

// haveBinary reports whether bin resolves to something runnable.
func haveBinary(bin string) bool {
	if _, err := exec.LookPath(bin); err == nil {
		return true
	}
	for _, p := range binaryCandidates(bin) {
		if isExecutable(p) {
			return true
		}
	}
	return false
}

// LlamaServerPath resolves the llama-server binary.
func (m *Manager) LlamaServerPath() string { return resolveBinary(LlamaServerBinary) }

// HaveLlamaServer reports whether llama-server is installed.
func (m *Manager) HaveLlamaServer() bool { return haveBinary(LlamaServerBinary) }

// LlamaCLIPath resolves the llama-cli binary.
func (m *Manager) LlamaCLIPath() string { return resolveBinary(LlamaCLIBinary) }

// HaveLlamaCLI reports whether llama-cli is installed.
func (m *Manager) HaveLlamaCLI() bool { return haveBinary(LlamaCLIBinary) }

// HaveLlamaRuntime reports whether a usable llama.cpp frontend is present.
// Either binary is enough to run local inference (server preferred, cli
// as a one-shot fallback).
func (m *Manager) HaveLlamaRuntime() bool {
	return m.HaveLlamaServer() || m.HaveLlamaCLI()
}

// pkgManager describes how to install llama.cpp via one system package
// manager. cmd is the manager binary; args are the install arguments
// (package name included); needsSudo asks us to prefix sudo when we are
// not already root.
type pkgManager struct {
	name      string
	cmd       string
	args      []string
	needsSudo bool
}

// llamaManagers is the ordered preference list. Homebrew is first because
// it ships an official, up-to-date `llama.cpp` formula (with both
// llama-server and llama-cli) on macOS and Linux; the native managers are
// best-effort fallbacks.
func llamaManagers() []pkgManager {
	managers := []pkgManager{
		{name: "Homebrew", cmd: "brew", args: []string{"install", "llama.cpp"}},
	}
	if runtime.GOOS == "linux" {
		managers = append(managers,
			pkgManager{name: "apt", cmd: "apt-get", args: []string{"install", "-y", "llama.cpp"}, needsSudo: true},
			pkgManager{name: "dnf", cmd: "dnf", args: []string{"install", "-y", "llama.cpp"}, needsSudo: true},
			pkgManager{name: "pacman", cmd: "pacman", args: []string{"-S", "--noconfirm", "llama.cpp"}, needsSudo: true},
			pkgManager{name: "zypper", cmd: "zypper", args: []string{"install", "-y", "llama.cpp"}, needsSudo: true},
		)
	}
	return managers
}

// EnsureLlamaRuntime installs llama.cpp via the system package manager if
// neither llama-server nor llama-cli is already available. log, if
// non-nil, receives human-readable progress lines. It returns a clear,
// actionable error when no supported package manager is found or the
// install fails.
func (m *Manager) EnsureLlamaRuntime(ctx context.Context, log func(string)) error {
	if m.HaveLlamaRuntime() {
		return nil
	}
	logf := func(format string, a ...any) {
		if log != nil {
			log(fmt.Sprintf(format, a...))
		}
	}

	var available []pkgManager
	for _, pm := range llamaManagers() {
		if _, err := exec.LookPath(pm.cmd); err == nil {
			available = append(available, pm)
		}
	}
	if len(available) == 0 {
		return fmt.Errorf("no supported package manager found to install llama.cpp.\n" +
			"  Install Homebrew (https://brew.sh) and run `brew install llama.cpp`,\n" +
			"  or install llama.cpp from https://github.com/ggml-org/llama.cpp")
	}

	var lastErr error
	for _, pm := range available {
		name, args := pm.cmd, pm.args
		if pm.needsSudo && os.Geteuid() != 0 {
			if _, err := exec.LookPath("sudo"); err == nil {
				args = append([]string{name}, args...)
				name = "sudo"
			}
		}
		logf("installing llama.cpp via %s (%s %s)...", pm.name, name, strings.Join(args, " "))
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			lastErr = fmt.Errorf("%s install failed: %w", pm.name, err)
			logf("  %s failed: %v", pm.name, err)
			continue
		}
		if m.HaveLlamaRuntime() {
			logf("llama.cpp installed.")
			return nil
		}
		lastErr = fmt.Errorf("%s reported success but no llama.cpp binary was found", pm.name)
	}
	return fmt.Errorf("could not install llama.cpp automatically: %w.\n"+
		"  Try `brew install llama.cpp` or build from https://github.com/ggml-org/llama.cpp", lastErr)
}
