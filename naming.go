package main

import (
	"strings"

	"wtm/internal/core"
)

// naming.go — root-side branch naming disclosures. The pure naming rules moved
// to internal/core; only the warning that needs the ui warnf seam stays here.

// warnBranchConvention discloses a branch without a recognized type prefix.
// A warning, not a rejection: conventions drive CI routing and search, but the
// user may skip them. Matching folds case, so a stored Feature/X still counts.
func warnBranchConvention(branch string) {
	for _, p := range core.BranchPrefixes {
		if strings.HasPrefix(strings.ToLower(branch), p) {
			return
		}
	}
	warnf("branch %q has no type prefix (e.g. feature/…); continuing", branch)
}
