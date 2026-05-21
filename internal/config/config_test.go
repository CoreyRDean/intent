package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadSupportsSectionedKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(`
backend = "openai"
model = "gpt-test"
timeout = "90s"

[backends.openai]
base_url = "https://example.test/v1"
model = "gpt-4.1-mini"

[daemon]
enabled = false
idle_unload_after = "45m"
host = "127.0.0.1"
port = "18080"

[cache]
enabled = true
`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := read(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if cfg.Backend != "openai" {
		t.Fatalf("backend=%q want %q", cfg.Backend, "openai")
	}
	if cfg.Model != "gpt-test" {
		t.Fatalf("model=%q want %q", cfg.Model, "gpt-test")
	}
	if cfg.Timeout != 90*time.Second {
		t.Fatalf("timeout=%s want %s", cfg.Timeout, 90*time.Second)
	}
	if got := cfg.Raw["backends.openai.base_url"]; got != "https://example.test/v1" {
		t.Fatalf("backends.openai.base_url=%q want %q", got, "https://example.test/v1")
	}
	if got := cfg.Raw["backends.openai.model"]; got != "gpt-4.1-mini" {
		t.Fatalf("backends.openai.model=%q want %q", got, "gpt-4.1-mini")
	}
	if got := cfg.Raw["daemon.host"]; got != "127.0.0.1" {
		t.Fatalf("daemon.host=%q want %q", got, "127.0.0.1")
	}
	if got := cfg.Raw["daemon.port"]; got != "18080" {
		t.Fatalf("daemon.port=%q want %q", got, "18080")
	}
	if cfg.DaemonEnabled {
		t.Fatalf("daemon enabled=%t want false", cfg.DaemonEnabled)
	}
	if cfg.DaemonIdleUnloadAfter != 45*time.Minute {
		t.Fatalf("daemon idle unload after=%s want %s", cfg.DaemonIdleUnloadAfter, 45*time.Minute)
	}
	if !cfg.CacheEnabled {
		t.Fatal("cache enabled=false want true")
	}
}

func TestReadSupportsLegacyFlatAliases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(`
daemon_enabled = false
daemon_idle_unload_after = "15m"
cache_enabled = false
`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := read(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if cfg.DaemonEnabled {
		t.Fatalf("daemon enabled=%t want false", cfg.DaemonEnabled)
	}
	if cfg.DaemonIdleUnloadAfter != 15*time.Minute {
		t.Fatalf("daemon idle unload after=%s want %s", cfg.DaemonIdleUnloadAfter, 15*time.Minute)
	}
	if cfg.CacheEnabled {
		t.Fatal("cache enabled=true want false")
	}
}

func TestWriteUsesSpecStyleDaemonAndCacheKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg := Defaults()
	cfg.DaemonEnabled = false
	cfg.DaemonIdleUnloadAfter = 45 * time.Minute
	cfg.CacheEnabled = false
	cfg.Raw["daemon.host"] = "127.0.0.1"
	cfg.Raw["backends.openai.base_url"] = "https://example.test/v1"

	if err := Write(path, cfg); err != nil {
		t.Fatalf("write config: %v", err)
	}

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	got := string(body)
	for _, want := range []string{
		`daemon.enabled = false`,
		`daemon.idle_unload_after = "45m0s"`,
		`cache.enabled = false`,
		`daemon.host = "127.0.0.1"`,
		`backends.openai.base_url = "https://example.test/v1"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("config missing %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{
		"daemon_enabled =",
		"daemon_idle_unload_after =",
		"cache_enabled =",
	} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("config unexpectedly contained legacy key %q:\n%s", unwanted, got)
		}
	}
}
