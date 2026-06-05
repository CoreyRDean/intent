//go:build linux

package llamaserver

import "syscall"

// procAttr puts llama-server in its own process group (so we can signal
// the whole group) and asks the kernel to SIGKILL it if the parent
// intent process dies — even on a crash or -9, where our deferred Close
// never runs. This is the safety net that keeps a request-scoped child
// from being orphaned with the model resident in memory.
func procAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		Setpgid:   true,
		Pdeathsig: syscall.SIGKILL,
	}
}
