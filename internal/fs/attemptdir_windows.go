//go:build windows

package fs

import "os"

// UserTempDirName returns the per-user temp dir component. Windows resolves
// os.TempDir() inside the user's profile, so no UID suffix is needed.
func UserTempDirName() string { return "wtm" }

// PrivateFallbackDir leaves ownership to the per-user temp directory ACL.
func PrivateFallbackDir(os.FileInfo) bool { return true }
