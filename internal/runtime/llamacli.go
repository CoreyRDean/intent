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

// LlamaCLIBinary is the executable name we look for and install. It is
// the one-shot inference frontend from llama.cpp.
const LlamaCLIBinary = "llama-cli"

// llamaCLICandidates are well-known absolute locations to check when
// llama-cli isn't on PATH — chiefly the Homebrew prefixes on macOS and
// Linux, where `brew install llama.cpp` drops the binary.
func llamaCLICandidates() []string {
	paths := []string{
		"/opt/homebrew/bin/" + LlamaCLIBinary,              // Apple Silicon brew
		"/usr/local/bin/" + LlamaCLIBinary,                 // Intel mac / manual
		"/home/linuxbrew/.linuxbrew/bin/" + LlamaCLIBinary, // shared linuxbrew
	}
	if home := os.Getenv("HOME"); home != "" {
		paths = append(paths, filepath.Join(home, ".linuxbrew", "bin", LlamaCLIBinary))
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

// LlamaCLIPath resolves the llama-cli binary: PATH first, then known
// install locations. Falls back to the bare name so callers still get a
// value to hand exec (which will re-resolve via PATH) when nothing is
// found yet.
func (m *Manager) LlamaCLIPath() string {
	if p, err := exec.LookPath(LlamaCLIBinary); err == nil {
		return p
	}
	for _, p := range llamaCLICandidates() {
		if isExecutable(p) {
			return p
		}
	}
	return LlamaCLIBinary
}

// HaveLlamaCLI reports whether a usable llama-cli is installed.
func (m *Manager) HaveLlamaCLI() bool {
	if _, err := exec.LookPath(LlamaCLIBinary); err == nil {
		return true
	}
	for _, p := range llamaCLICandidates() {
		if isExecutable(p) {
			return true
		}
	}
	return false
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

// llamaCLIManagers is the ordered preference list. Homebrew is first
// because it ships an official, up-to-date `llama.cpp` formula on both
// macOS and Linux; the native managers are best-effort fallbacks.
func llamaCLIManagers() []pkgManager {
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

// EnsureLlamaCLI installs llama-cli via the system package manager if it
// isn't already available. log, if non-nil, receives human-readable
// progress lines. It returns a clear, actionable error when no supported
// package manager is found or the install fails.
func (m *Manager) EnsureLlamaCLI(ctx context.Context, log func(string)) error {
	if m.HaveLlamaCLI() {
		return nil
	}
	logf := func(format string, a ...any) {
		if log != nil {
			log(fmt.Sprintf(format, a...))
		}
	}

	managers := llamaCLIManagers()
	var available []pkgManager
	for _, pm := range managers {
		if _, err := exec.LookPath(pm.cmd); err == nil {
			available = append(available, pm)
		}
	}
	if len(available) == 0 {
		return fmt.Errorf("no supported package manager found to install %s.\n"+
			"  Install Homebrew (https://brew.sh) and run `brew install llama.cpp`,\n"+
			"  or install llama.cpp from https://github.com/ggml-org/llama.cpp", LlamaCLIBinary)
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
		logf("installing %s via %s (%s %s)...", LlamaCLIBinary, pm.name, name, strings.Join(args, " "))
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			lastErr = fmt.Errorf("%s install failed: %w", pm.name, err)
			logf("  %s failed: %v", pm.name, err)
			continue
		}
		if m.HaveLlamaCLI() {
			logf("%s installed.", LlamaCLIBinary)
			return nil
		}
		lastErr = fmt.Errorf("%s reported success but %s still not found", pm.name, LlamaCLIBinary)
	}
	return fmt.Errorf("could not install %s automatically: %w.\n"+
		"  Try `brew install llama.cpp` or build from https://github.com/ggml-org/llama.cpp", LlamaCLIBinary, lastErr)
}
