// Package fs holds the filesystem primitives and OS-specific helpers (atomic
// writes, locks, rename, birth time, attempt dir, parallel pool, time parsing)
// plus the process helpers shared by git/cp call sites. As a leaf package it
// imports only the standard library plus the documented x/sys exception, so
// internal/git can reuse it without importing ui.
package fs

import (
	"context"
	"os/exec"
	"sync/atomic"
)

// ChildCtx is the run's kill scope for ChildCommand: one renderer.
var ChildCtx atomic.Pointer[context.Context]

// ChildCommand builds a command that dies when the renderer's run cancels.
// It uses the kill scope only when one is installed; otherwise the command
// is plain exec.Command.
func ChildCommand(name string, args ...string) *exec.Cmd {
	if c := ChildCtx.Load(); c != nil {
		return exec.CommandContext(*c, name, args...)
	}
	return exec.Command(name, args...)
}
