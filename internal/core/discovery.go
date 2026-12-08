package core

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"wtm/internal/git"
)

// discovery.go — the pure discovery helpers shared by the root orchestration
// pipeline. The pipeline itself (discoverInputs, fetchDiscoveryInputs,
// scanWorktrees, worktreeInventory) stays in the root package.

// SortWorktrees orders main first, then most recently used, then path — a
// total order, so machine output never depends on git's listing order.
func SortWorktrees(wts []Worktree) {
	sort.Slice(wts, func(i, j int) bool {
		a, b := wts[i], wts[j]
		if a.Main != b.Main {
			return a.Main
		}
		if !a.LastUsed.Equal(b.LastUsed) {
			return a.LastUsed.After(b.LastUsed)
		}
		return a.Path < b.Path
	})
}

// DiscoverUpstreams returns the configured tracking branches, or the warning
// that explains their absence. It reports upward because the caller emits
// warnings after the parallel batch joins, which keeps their order stable.
func DiscoverUpstreams(root string) (map[string]git.Upstream, string) {
	ups, err := git.BranchUpstreams(root)
	if err != nil {
		return map[string]git.Upstream{}, fmt.Sprintf("upstreams unavailable: %s", err)
	}
	return ups, ""
}

// FirstDiscoveryFailure returns the first reader failure: the abort check
// precedes the workers' errors so an interrupt preempts their results.
func FirstDiscoveryFailure(abortErr, rawErr, sessionsErr error) error {
	if abortErr != nil {
		return abortErr
	}
	if rawErr != nil {
		return rawErr
	}
	return sessionsErr
}

// DisplayPath shortens the home directory to ~ so the PATH column budgets for
// the path a human recognizes, not for an invariant absolute prefix.
func DisplayPath(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	if p == home {
		return "~"
	}
	if strings.HasPrefix(p, home+string(os.PathSeparator)) {
		return "~" + p[len(home):]
	}
	return p
}
