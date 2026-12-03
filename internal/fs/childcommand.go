// Package fs exposes process helpers shared by git/cp call sites. It stays
// dependency-free so leaf packages (future internal/git, internal/fs content)
// can reuse it without importing ui.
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
