package fs

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"wtm/internal/testutil"
)

// TestFileBirthTime pins the platform helper contract: a missing path has no
// mark, and changing mtime never moves the birth time. Filesystems that record
// no birth time (some Linux mounts, older kernels) skip the positive checks
// unless WTM_REQUIRE_BTIME is set.
func TestFileBirthTime(t *testing.T) {
	dir := t.TempDir()
	if !FileBirthTime(filepath.Join(dir, "absent")).IsZero() {
		t.Error("a missing path must have no birth time")
	}

	path := filepath.Join(dir, "stamped")
	testutil.WriteFile(t, path, "x", 0o644)
	birth := FileBirthTime(path)
	if birth.IsZero() {
		if os.Getenv(testutil.RequireBtimeEnv) != "" {
			t.Fatal("filesystem records no birth time, but WTM_REQUIRE_BTIME requires one")
		}
		t.Skip("filesystem records no birth time")
	}
	if d := time.Since(birth); d < -time.Minute || d > 10*time.Minute {
		t.Errorf("birth time %v is not near now (%v)", birth, d)
	}
	// A future stamp cannot lower a birth time; APFS lowers it when mtime is
	// set before birth, which is not a git write pattern.
	stamp := time.Now().Add(365 * 24 * time.Hour)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if got := FileBirthTime(path); !got.Equal(birth) {
		t.Errorf("birth time moved with mtime: %v -> %v", birth, got)
	}
}
