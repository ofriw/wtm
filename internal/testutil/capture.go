package testutil

import (
	"io"
	"os"
	"testing"
)

// CaptureStderr runs fn while capturing writes to stderr and returns them.
// Root tests keep a thin shim of the same name; usage tests use this directly.
func CaptureStderr(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	defer func() {
		os.Stderr = old
		_ = w.Close()
	}()
	done := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	var out string
	func() {
		defer func() {
			_ = w.Close()
			out = <-done
			_ = r.Close()
		}()
		fn()
	}()
	return out
}
