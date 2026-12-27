package harness

import (
	"os"
	"path/filepath"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/testutil"
)

func hiddenSessionDirectory(t *testing.T) string {
	t.Helper()
	return testutil.HiddenSessionDirectory(t, agent.PiAgent.ConfigDir(), tempTestTime)
}

func TestPiSymlinkDirectoryHasUnknownAge(t *testing.T) {
	sandbox(t)
	link := hiddenSessionDirectory(t)
	info, err := os.Stat(link)
	if err != nil || !info.ModTime().Equal(tempTestTime) {
		t.Fatalf("fixture directory age = %v, %v", info, err)
	}
	_, unverified, err := IndexSessionsStrict(nil)
	if err != nil || len(unverified) != 1 {
		t.Fatalf("symlink discovery = %v, %v", unverified, err)
	}
	if unverified[0].Path != link || !unverified[0].ModTime.IsZero() {
		t.Fatalf("symlink directory must have unknown age: %+v", unverified[0])
	}
}

func TestPiSymlinkFileRetainsTargetAge(t *testing.T) {
	for _, age := range []time.Time{tempTestTime, tempNow} {
		t.Run(age.Format(time.RFC3339), func(t *testing.T) {
			sandbox(t)
			target := filepath.Join(t.TempDir(), "target.jsonl")
			testutil.WriteFile(t, target, "{}\n", 0o600)
			if err := os.Chtimes(target, age, age); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(agent.PiAgent.ConfigDir(), "sessions", "linked.jsonl")
			testutil.MustSymlink(t, target, link)
			_, unverified, err := IndexSessionsStrict(nil)
			if err != nil || len(unverified) != 1 || !unverified[0].ModTime.Equal(age) {
				t.Fatalf("file symlink target age = %+v, %v; want %v", unverified, err, age)
			}
		})
	}
}
