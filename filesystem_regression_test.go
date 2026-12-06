package main

import (
	"testing"
)

// filesystem_regression_test.go — stdout JSON contract pinned at the
// application boundary; the underlying fs storage contracts (canonical paths,
// copy/clone trees, JSON IO) live in internal/fs.

func TestPrintJSON(t *testing.T) {
	out := captureStdout(t, func() {
		if err := printJSON(map[string]any{"a": 1}); err != nil {
			t.Errorf("printJSON: %v", err)
		}
	})
	if want := "{\n  \"a\": 1\n}\n"; out != want {
		t.Fatalf("printJSON = %q, want %q", out, want)
	}
}
