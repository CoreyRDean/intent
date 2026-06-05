package llamaserver

import (
	"strings"
	"testing"
)

func TestFreeLoopbackPort(t *testing.T) {
	p, err := freeLoopbackPort("127.0.0.1")
	if err != nil {
		t.Fatalf("freeLoopbackPort: %v", err)
	}
	if p <= 0 || p > 65535 {
		t.Fatalf("port out of range: %d", p)
	}
}

func TestCappedBuffer_RetainsTail(t *testing.T) {
	b := &cappedBuffer{max: 8}
	if _, err := b.Write([]byte("abcdefghij")); err != nil { // 10 bytes into an 8-byte cap
		t.Fatal(err)
	}
	if got := b.String(); got != "cdefghij" {
		t.Fatalf("capped buffer = %q, want %q", got, "cdefghij")
	}
}

func TestCappedBuffer_ReportsFullWriteLen(t *testing.T) {
	b := &cappedBuffer{max: 4}
	n, err := b.Write([]byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 {
		t.Fatalf("Write returned %d, want 5 (full input length)", n)
	}
}

func TestCacheIdentity_DistinctPerModel(t *testing.T) {
	a := New("llama-server", "/cache/models/a.gguf")
	b := New("llama-server", "/cache/models/b.gguf")
	if a.CacheIdentity() == b.CacheIdentity() {
		t.Fatal("different models should yield different cache identities")
	}
	if !strings.HasPrefix(a.CacheIdentity(), "llama-server|") {
		t.Fatalf("cache identity = %q, want llama-server prefix", a.CacheIdentity())
	}
	if a.Name() != "llama-server" {
		t.Fatalf("Name() = %q", a.Name())
	}
}

// Close must be safe when the server never started (no process spawned).
func TestClose_BeforeStartIsNoop(t *testing.T) {
	b := New("llama-server", "/cache/models/a.gguf")
	if err := b.Close(); err != nil {
		t.Fatalf("Close before start: %v", err)
	}
	// Idempotent.
	if err := b.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}
