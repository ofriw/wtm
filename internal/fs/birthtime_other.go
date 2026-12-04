//go:build !darwin && !linux && !windows

package fs

import "time"

// FileBirthTime reports no creation mark on platforms without a reliable birth
// time, so AGE reads "-" instead of guessing from mtime.
func FileBirthTime(string) time.Time { return time.Time{} }
