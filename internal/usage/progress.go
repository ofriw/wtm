package usage

import (
	"context"
	"fmt"
	"os"
	"strings"
	"unicode"
)

// Progress is the minimal render handle the usage subsystem needs from the
// root command: detail text, run cancellation (abort), cancellable I/O
// context, and warning disclosure. Root's *progress implements it; a nil
// renderer is represented by nopProgress, so machine-output modes never lose a
// warning.
type Progress interface {
	Detail(string)
	Abort() error
	Context() context.Context
	Warnf(string, ...any)
}

// nopProgress is the nil-renderer seam: detail is dropped, abort/context are
// live, and warnings fall back to plain stderr exactly as the root nil-handle
// path did.
type nopProgress struct{}

func (nopProgress) Detail(string)            {}
func (nopProgress) Abort() error             { return nil }
func (nopProgress) Context() context.Context { return context.Background() }
func (nopProgress) Warnf(format string, a ...any) {
	fmt.Fprint(os.Stderr, "warning: "+cleanWarningText(fmt.Sprintf(format, a...))+"\n")
}

// progressOrNop maps a nil Progress (untyped nil) to nopProgress so callers
// can keep passing nil without a panic; a non-nil handle passes through.
func progressOrNop(p Progress) Progress {
	if p == nil {
		return nopProgress{}
	}
	return p
}

// cleanWarningText makes one warning single-line: control characters collapse
// to spaces and whitespace runs to one space.
func cleanWarningText(s string) string {
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(clean), " ")
}

// progressWarn adapts a progress handle to the catalog warning seam. Warnings
// ride the renderer when one runs and fall back to plain stderr otherwise:
// money must not vanish silently in machine-output modes.
func progressWarn(p Progress) warnSink {
	return func(err error) { p.Warnf("%v", err) }
}
