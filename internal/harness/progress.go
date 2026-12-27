package harness

import (
	"fmt"
	"os"

	"wtm/internal/core"
)

// Progress is the minimal render handle the harness needs from the root
// command: detail text, run cancellation (abort), and warning disclosure.
// Root's *progress implements it. The scan calls only these three — never
// phase/advance.
type Progress interface {
	Detail(string)
	Abort() error
	Warnf(string, ...any)
}

// nopProgress is the nil-renderer seam: detail is dropped, abort is live
// (always nil), and warnings fall back to plain stderr exactly as the root
// typed-nil handle path did.
type nopProgress struct{}

func (nopProgress) Detail(string) {}
func (nopProgress) Abort() error  { return nil }
func (nopProgress) Warnf(format string, a ...any) {
	fmt.Fprint(os.Stderr, core.WarnPrefix+core.CleanWarningText(fmt.Sprintf(format, a...))+"\n")
}

// progressOrNop maps a nil Progress (untyped nil interface) to nopProgress so
// callers can pass nil without a panic; a non-nil handle — including a
// typed-nil root *progress, whose methods are nil-safe — passes through.
func progressOrNop(p Progress) Progress {
	if p == nil {
		return nopProgress{}
	}
	return p
}

// warnProgress discloses a warning through p, normalizing nil first so a nil
// interface never reaches Warnf. A typed-nil handle keeps its own Warnf,
// which prints plain stderr — identical output either way.
func warnProgress(p Progress, format string, a ...any) {
	progressOrNop(p).Warnf(format, a...)
}

// warnPlainf is the plain-stderr warning seam for work that never runs under
// a renderer (patchDatabasePath): byte-identical to the root nil-progress
// warn path, via the core-owned prefix and cleaning.
func warnPlainf(format string, a ...any) {
	nopProgress{}.Warnf(format, a...)
}
