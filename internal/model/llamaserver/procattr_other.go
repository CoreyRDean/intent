//go:build !linux

package llamaserver

import "syscall"

// procAttr puts llama-server in its own process group so Close can signal
// the whole group. Non-Linux platforms (notably macOS) have no
// Pdeathsig equivalent, so a hard kill (-9) of the parent can orphan the
// child; normal exits and signals are handled by the deferred Close.
func procAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
