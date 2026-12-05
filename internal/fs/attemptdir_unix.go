//go:build !windows

package fs

import (
	"fmt"
	"os"
	"syscall"
)

// UserTempDirName scopes fallback markers to one user in a shared temp dir.
func UserTempDirName() string { return fmt.Sprintf("wtm-%d", os.Getuid()) }

// PrivateFallbackDir requires owner-only permissions and current-user
// ownership on Unix. A foreign-owned 0700 dir would make every marker write
// fail and its contents unreadable, so the cooldown silently disappears.
func PrivateFallbackDir(info os.FileInfo) bool {
	if info.Mode().Perm() != 0o700 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Getuid())
}
