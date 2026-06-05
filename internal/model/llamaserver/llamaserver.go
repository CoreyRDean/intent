// Package llamaserver runs local inference through a request-scoped
// llama.cpp `llama-server` child process.
//
// Unlike the one-shot `llama-cli` path, the server is started once on the
// first inference of an `intent` invocation and held warm for the rest of
// that invocation — so the engine's tool-call loop reuses the loaded
// weights and KV cache instead of reloading the model on every step. And
// because the server speaks the OpenAI-compatible /v1/chat/completions
// API, the native messages array (system/user/assistant/tool) is sent
// as-is: no flattening into a single prompt.
//
// It is *not* a daemon. The process is bound to a private loopback port,
// owned by this one CLI invocation, and killed on Close (and, on Linux,
// auto-killed by the kernel if intent dies — see procAttr). There is no
// persistent listener and nothing to manage between commands.
package llamaserver

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/CoreyRDean/intent/internal/model"
	"github.com/CoreyRDean/intent/internal/model/llamafile"
)

// Backend manages the llama-server child and delegates inference to an
// OpenAI-compatible HTTP client pointed at it. The zero value is not
// usable; construct with New.
type Backend struct {
	BinaryPath   string        // path to llama-server
	ModelPath    string        // path to the .gguf to load
	ModelTag     string        // cosmetic; feeds the cache identity
	ContextSize  int           // -c, 0 = llama.cpp default
	GPULayers    int           // -ngl, -1 = let llama.cpp decide
	Host         string        // loopback only; default 127.0.0.1
	StartupGrace time.Duration // how long to wait for /health

	startOnce sync.Once
	startErr  error

	mu      sync.Mutex
	cmd     *exec.Cmd
	inner   *llamafile.Backend
	stopped bool
	logBuf  *cappedBuffer
}

// New constructs a Backend for the given binary and model.
func New(binary, modelPath string) *Backend {
	if binary == "" {
		binary = "llama-server"
	}
	return &Backend{
		BinaryPath:   binary,
		ModelPath:    modelPath,
		Host:         "127.0.0.1",
		GPULayers:    -1,
		StartupGrace: 120 * time.Second,
		logBuf:       &cappedBuffer{max: 8 << 10},
	}
}

func (b *Backend) Name() string { return "llama-server" }

// CacheIdentity is derived from config alone so it can be computed for
// the cache key without starting the server.
func (b *Backend) CacheIdentity() string {
	return "llama-server|" + b.ModelPath + "|" + b.ModelTag
}

// Available ensures the server is up and healthy.
func (b *Backend) Available(ctx context.Context) error {
	if err := b.ensureStarted(ctx); err != nil {
		return err
	}
	return b.inner.Available(ctx)
}

// Complete starts the server if needed, then delegates over HTTP. The
// inner client sends the native messages array, so there is no flattening.
func (b *Backend) Complete(ctx context.Context, in model.CompleteRequest) (*model.Response, error) {
	if err := b.ensureStarted(ctx); err != nil {
		return nil, err
	}
	return b.inner.Complete(ctx, in)
}

// CompleteStructured implements model.StructuredBackend via the inner
// HTTP client's grammar-constrained path.
func (b *Backend) CompleteStructured(ctx context.Context, in model.StructuredRequest) ([]byte, error) {
	if err := b.ensureStarted(ctx); err != nil {
		return nil, err
	}
	return b.inner.CompleteStructured(ctx, in)
}

// ensureStarted spawns llama-server exactly once and waits for /health.
func (b *Backend) ensureStarted(ctx context.Context) error {
	b.startOnce.Do(func() { b.startErr = b.start(ctx) })
	return b.startErr
}

func (b *Backend) start(ctx context.Context) error {
	if b.ModelPath == "" {
		return fmt.Errorf("llama-server: no model path configured")
	}
	host := b.Host
	if host == "" {
		host = "127.0.0.1"
	}
	port, err := freeLoopbackPort(host)
	if err != nil {
		return fmt.Errorf("llama-server: pick port: %w", err)
	}

	args := []string{
		"-m", b.ModelPath,
		"--host", host,
		"--port", fmt.Sprintf("%d", port),
	}
	if b.ContextSize > 0 {
		args = append(args, "-c", fmt.Sprintf("%d", b.ContextSize))
	}
	if b.GPULayers >= 0 {
		args = append(args, "-ngl", fmt.Sprintf("%d", b.GPULayers))
	}

	cmd := exec.Command(b.BinaryPath, args...)
	cmd.Stdout = b.logBuf
	cmd.Stderr = b.logBuf
	cmd.Stdin = nil
	cmd.SysProcAttr = procAttr()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start llama-server (%s): %w", b.BinaryPath, err)
	}

	b.mu.Lock()
	b.cmd = cmd
	b.mu.Unlock()

	endpoint := fmt.Sprintf("http://%s:%d", host, port)
	if err := b.waitHealthy(ctx, endpoint); err != nil {
		b.kill()
		return fmt.Errorf("llama-server did not become ready: %w (log tail: %s)", err, b.logBuf.String())
	}

	inner := llamafile.New(endpoint)
	inner.ModelTag = b.ModelTag
	b.mu.Lock()
	b.inner = inner
	b.mu.Unlock()
	return nil
}

// waitHealthy polls /health until the server reports ready, the process
// exits, ctx is canceled, or StartupGrace elapses. Startup is bounded by
// StartupGrace independent of any short per-request deadline, but ctx
// cancellation (e.g. Ctrl-C) still aborts immediately.
func (b *Backend) waitHealthy(ctx context.Context, endpoint string) error {
	deadline := time.Now().Add(b.StartupGrace)
	cli := &http.Client{Timeout: 2 * time.Second}
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !b.processAlive() {
			return fmt.Errorf("process exited before becoming ready")
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/health", nil)
		resp, err := cli.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("timeout after %s", b.StartupGrace)
}

func (b *Backend) processAlive() bool {
	b.mu.Lock()
	cmd := b.cmd
	b.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return false
	}
	return cmd.Process.Signal(syscall.Signal(0)) == nil
}

// Close kills the server. Safe to call multiple times and when the
// server never started. It implements io.Closer so the CLI can defer it.
func (b *Backend) Close() error {
	b.kill()
	return nil
}

func (b *Backend) kill() {
	b.mu.Lock()
	cmd := b.cmd
	if b.stopped || cmd == nil || cmd.Process == nil {
		b.stopped = true
		b.mu.Unlock()
		return
	}
	b.stopped = true
	b.mu.Unlock()

	pid := cmd.Process.Pid
	signalGroup := func(sig syscall.Signal) {
		// Signal the whole process group (negative pid) so any worker
		// llama-server forked also dies; fall back to the bare pid.
		if pgid, err := syscall.Getpgid(pid); err == nil && pgid > 0 && pgid != os.Getpid() {
			_ = syscall.Kill(-pgid, sig)
		}
		_ = cmd.Process.Signal(sig)
	}

	signalGroup(syscall.SIGTERM)
	done := make(chan struct{})
	go func() { _, _ = cmd.Process.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		signalGroup(syscall.SIGKILL)
		<-waitOrTimeout(cmd, 2*time.Second)
	}
}

func waitOrTimeout(cmd *exec.Cmd, d time.Duration) <-chan struct{} {
	ch := make(chan struct{})
	go func() {
		_, _ = cmd.Process.Wait()
		close(ch)
	}()
	out := make(chan struct{})
	go func() {
		select {
		case <-ch:
		case <-time.After(d):
		}
		close(out)
	}()
	return out
}

// freeLoopbackPort asks the OS for an unused port on host by binding :0
// and reading back the assignment. There is a small race between closing
// the probe listener and llama-server binding the port, but for a local
// request-scoped child that is acceptable.
func freeLoopbackPort(host string) (int, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// cappedBuffer is a goroutine-safe writer that retains only the last max
// bytes — enough to surface a startup failure without growing unbounded
// over a long session.
type cappedBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.buf = append(c.buf, p...)
	if len(c.buf) > c.max {
		c.buf = c.buf[len(c.buf)-c.max:]
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return string(c.buf)
}

// compile-time assertions for the optional capabilities the CLI relies on.
var (
	_ model.Backend           = (*Backend)(nil)
	_ model.StructuredBackend = (*Backend)(nil)
	_ io.Closer               = (*Backend)(nil)
)
