package core

import (
	"strings"
	"unicode"
)

// WarnPrefix labels every non-fatal disclosure line, wherever it is emitted.
// Single source of truth for the warning prefix shared by the root ui and the
// internal/usage nop renderer.
const WarnPrefix = "warning: "

// CleanWarningText makes one warning single-line: control characters collapse
// to spaces and whitespace runs to one space. A hostile cause (a model name
// carrying newlines or tabs) interpolates into warnings, so only display text
// is cleaned; raw values stay in JSON.
func CleanWarningText(s string) string {
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(clean), " ")
}
