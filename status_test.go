package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"wtm/internal/agent"
	"wtm/internal/core"
	"wtm/internal/fs"
	"wtm/internal/git"
	"wtm/internal/harness"
	"wtm/internal/testutil"
	"wtm/internal/usage"
)

// status_test.go — Tier-1 contracts for status, workspace and activity.
// Discovery runs against a real repo with linked worktrees; time-based helpers
// pin RELATIVE mtimes so assertions never race the wall clock.

func setMtime(t *testing.T, path string, when time.Time) {
	t.Helper()
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatalf("chtimes %s: %v", path, err)
	}
}

func TestWorktreeUnused(t *testing.T) {
	now := time.Now()
	ttl := 10 * time.Hour
	cases := []struct {
		name     string
		lastUsed time.Time
		want     bool
	}{
		{"zero LastUsed is unused", time.Time{}, true},
		{"younger than ttl is in use", now.Add(-time.Hour), false},
		{"exactly ttl is still in use (cutoff is exclusive)", now.Add(-ttl), false},
		{"older than ttl is unused", now.Add(-ttl - time.Second), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := core.Worktree{LastUsed: tc.lastUsed}
			if got := w.Unused(now, ttl); got != tc.want {
				t.Fatalf("unused(now, %v) = %v, want %v", ttl, got, tc.want)
			}
		})
	}
}

func TestWorktreeStatus(t *testing.T) {
	now := time.Now()
	ttl := 10 * time.Hour
	cases := []struct {
		name     string
		lastUsed time.Time
		want     string
	}{
		{"zero is UNUSED", time.Time{}, "UNUSED"},
		{"recent is ACTIVE", now.Add(-time.Hour), "ACTIVE"},
		{"exactly ttl is ACTIVE", now.Add(-ttl), "ACTIVE"},
		{"older than ttl is UNUSED", now.Add(-ttl - time.Second), "UNUSED"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := core.Worktree{LastUsed: tc.lastUsed}
			if got := w.Status(now, ttl); got != tc.want {
				t.Fatalf("status = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBranchName(t *testing.T) {
	if got := (core.Worktree{}).BranchName(); got != "(detached)" {
		t.Fatalf("empty branch = %q, want (detached)", got)
	}
	if got := (core.Worktree{Branch: "main"}).BranchName(); got != "main" {
		t.Fatalf("named branch = %q, want main", got)
	}
}

func TestSortWorktrees(t *testing.T) {
	base := time.Now()
	wts := []core.Worktree{
		{Path: "/e", LastUsed: base},
		{Path: "/d", LastUsed: base},
		{Path: "/active-new", LastUsed: base.Add(time.Hour)},
		{Path: "/main", Main: true, LastUsed: base.Add(-time.Hour)},
		{Path: "/active-old", LastUsed: base.Add(-time.Hour)},
	}
	core.SortWorktrees(wts)
	want := []string{"/main", "/active-new", "/d", "/e", "/active-old"}
	for i, p := range want {
		if wts[i].Path != p {
			t.Fatalf("order[%d] = %q, want %q (full: %v)", i, wts[i].Path, p, wts)
		}
	}
}

// wtlSessionWins pins the Pi session as the newest activity source.
func wtlSessionWins(t *testing.T, repo string, now time.Time) time.Time {
	t.Helper()
	want := now.Add(-time.Hour)
	mkSession(t, repo, "s", want)
	setMtime(t, filepath.Join(repo, ".git"), now.Add(-3*time.Hour))
	testutil.WriteFile(t, filepath.Join(repo, "dirty.txt"), "x", 0o644)
	setMtime(t, filepath.Join(repo, "dirty.txt"), now.Add(-4*time.Hour))
	return want
}

// wtlGitDirWins pins the .git mtime as the newest activity source.
func wtlGitDirWins(t *testing.T, repo string, now time.Time) time.Time {
	t.Helper()
	want := now.Add(-time.Hour)
	setMtime(t, filepath.Join(repo, ".git"), want)
	mkSession(t, repo, "s", now.Add(-3*time.Hour))
	testutil.WriteFile(t, filepath.Join(repo, "dirty.txt"), "x", 0o644)
	setMtime(t, filepath.Join(repo, "dirty.txt"), now.Add(-4*time.Hour))
	return want
}

// wtlCommitWins pins the latest commit time as the newest activity source.
func wtlCommitWins(t *testing.T, repo string, now time.Time) time.Time {
	t.Helper()
	want := now.Add(-time.Hour).Truncate(time.Second)
	t.Setenv("GIT_AUTHOR_DATE", want.Format(time.RFC3339))
	t.Setenv("GIT_COMMITTER_DATE", want.Format(time.RFC3339))
	testutil.WriteFile(t, filepath.Join(repo, "later.txt"), "x", 0o644)
	testutil.GitCommit(t, repo, "later", "later.txt")
	setMtime(t, filepath.Join(repo, ".git"), now.Add(-3*time.Hour))
	mkSession(t, repo, "s", now.Add(-5*time.Hour))
	return want
}

// wtlDirtyWins pins a modified untracked file as the newest activity source.
func wtlDirtyWins(t *testing.T, repo string, now time.Time) time.Time {
	t.Helper()
	want := now.Add(-time.Hour)
	testutil.WriteFile(t, filepath.Join(repo, "dirty.txt"), "x", 0o644)
	setMtime(t, filepath.Join(repo, "dirty.txt"), want)
	setMtime(t, filepath.Join(repo, ".git"), now.Add(-3*time.Hour))
	mkSession(t, repo, "s", now.Add(-4*time.Hour))
	return want
}

// wtlChunkHoundIgnored proves .chunkhound/* never counts as activity.
func wtlChunkHoundIgnored(t *testing.T, repo string, now time.Time) time.Time {
	t.Helper()
	want := now.Add(-2 * time.Hour) // .git mtime; the only commit is the 2020 seed
	setMtime(t, filepath.Join(repo, ".git"), want)
	ch := harness.ChunkhoundDBPath(repo)
	testutil.WriteFile(t, ch, "db", 0o644)
	setMtime(t, ch, now.Add(-time.Hour))
	return want
}

func TestWorktreeLastUsed(t *testing.T) {
	sandbox(t)
	now := time.Now()
	cases := []struct {
		name  string
		setup func(t *testing.T, repo string, now time.Time) time.Time
	}{
		{"session mtime is newest", wtlSessionWins},
		{"git dir mtime is newest", wtlGitDirWins},
		{"commit time is newest", wtlCommitWins},
		{"modified untracked file is newest", wtlDirtyWins},
		{"chunkhound db is not activity", wtlChunkHoundIgnored},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := testutil.InitRepo(t, "main")
			testutil.GitTestCommit(t, repo)
			want := tc.setup(t, repo, now)
			backdateActivityIndex(t, repo, now.Add(-6*time.Hour))
			idx := mustIndexSessions(t)
			if got := worktreeLastUsed(repo, idx, nil, time.Now()); !got.Equal(want) {
				t.Fatalf("worktreeLastUsed = %v, want %v", got, want)
			}
		})
	}
	t.Run("future timestamp is clamped to now", func(t *testing.T) {
		repo := testutil.InitRepo(t, "main")
		testutil.GitTestCommit(t, repo)
		mkSession(t, repo, "future", now.Add(48*time.Hour))
		idx := mustIndexSessions(t)
		got := worktreeLastUsed(repo, idx, nil, time.Now())
		if got.After(now.Add(time.Minute)) {
			t.Fatalf("future timestamp not clamped: %v", got)
		}
		if got.Before(now.Add(-time.Minute)) {
			t.Fatalf("clamp lost recency: %v", got)
		}
	})
}

// TestNowFunc pins the clock seam: absent env reads the wall clock, a valid
// RFC3339 value is honored, and a malformed value falls back silently because
// warnNowEnv discloses it once at dispatch, outside any renderer window.
func TestNowFunc(t *testing.T) {
	// t.Setenv restores the original value at cleanup; unset here to hit the
	// true absent-env path, not just the empty-value one.
	t.Setenv(nowEnv, "")
	_ = os.Unsetenv(nowEnv)
	if got := nowFunc(); got.Before(time.Now().Add(-time.Minute)) {
		t.Errorf("absent env = %v, want the wall clock", got)
	}
	t.Setenv(nowEnv, "2026-01-01T00:00:00Z")
	if got := nowFunc(); !got.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("valid env = %v, want 2026-01-01T00:00:00Z", got)
	}
}

// TestMalformedNowDisclosedOnceAtDispatch pins the placement: the clock warning
// must land before any renderer starts, so dispatch owns it and nowFunc stays
// silent (a raw write inside a frame would be erased by the next frame).
func TestMalformedNowDisclosedOnceAtDispatch(t *testing.T) {
	t.Setenv(nowEnv, "nope")
	warned := captureStderr(t, func() {
		_ = dispatch("bogus", &globals{color: colorAuto, progress: progressAuto}, nil)
	})
	if n := strings.Count(warned, `WTM_NOW "nope"`); n != 1 {
		t.Errorf("disclosures = %d, want 1: %q", n, warned)
	}
	var got time.Time
	silent := captureStderr(t, func() { got = nowFunc() })
	if got.Before(time.Now().Add(-time.Minute)) {
		t.Errorf("malformed env = %v, want the wall clock", got)
	}
	if silent != "" {
		t.Errorf("nowFunc must not write inside a renderer window: %q", silent)
	}
}

// TestWorktreeCreated pins the creation contract: the .git entry's filesystem
// birth time, the WTM_CREATED_AT test seam, and a missing .git entry that must
// never read as a real zero age.
func TestWorktreeCreated(t *testing.T) {
	t.Setenv(createdAtEnv, "")
	_ = os.Unsetenv(createdAtEnv)
	dir := t.TempDir()
	if !worktreeCreated(dir, time.Now()).IsZero() {
		t.Error("a worktree without a .git entry must have no creation mark")
	}

	gitEntry := filepath.Join(dir, ".git")
	testutil.WriteFile(t, gitEntry, "gitdir: /elsewhere\n", 0o644)
	birth := fs.FileBirthTime(gitEntry)
	if birth.IsZero() {
		if os.Getenv(testutil.RequireBtimeEnv) != "" {
			t.Fatal("filesystem records no birth time, but WTM_REQUIRE_BTIME requires one")
		}
		t.Log("filesystem records no birth time; AGE is unknown here")
	}
	now := time.Now()
	if got := worktreeCreated(dir, now); !got.Equal(birth) {
		t.Errorf("worktreeCreated = %v, want the .git entry birth time %v", got, birth)
	}

	// The seam must win over the filesystem fact, for both RFC3339 forms.
	pin := time.Date(2020, 1, 1, 0, 0, 0, 123456789, time.UTC)
	t.Setenv(createdAtEnv, pin.Format(time.RFC3339Nano))
	if got := worktreeCreated(dir, now); !got.Equal(pin) {
		t.Errorf("worktreeCreated = %v, want the %s pin %v", got, createdAtEnv, pin)
	}
	whole := time.Date(2021, 6, 7, 8, 9, 10, 0, time.UTC)
	t.Setenv(createdAtEnv, whole.Format(time.RFC3339))
	if got := worktreeCreated(dir, now); !got.Equal(whole) {
		t.Errorf("worktreeCreated = %v, want the %s pin %v", got, createdAtEnv, whole)
	}
	t.Setenv(createdAtEnv, "nope")
	if got := worktreeCreated(dir, now); !got.Equal(birth) {
		t.Errorf("malformed %s = %v, want the filesystem birth time %v", createdAtEnv, got, birth)
	}
}

// TestFutureCreatedAtYieldsNoAge pins the future-timestamp policy: a creation
// mark after the report instant is no mark, so AGE renders "-" and JSON omits
// ageSeconds, instead of a clamped, positive-looking zero.
func TestFutureCreatedAtYieldsNoAge(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	t.Setenv(createdAtEnv, now.Add(365*24*time.Hour).Format(time.RFC3339))
	if got := worktreeCreated(dir, now); !got.IsZero() {
		t.Errorf("worktreeCreated = %v, want no mark for a future creation mark", got)
	}
	t.Setenv(createdAtEnv, now.Add(-24*time.Hour).Format(time.RFC3339))
	if got := worktreeCreated(dir, now); got.IsZero() {
		t.Error("worktreeCreated = zero, want a real mark for a past creation mark")
	}
}

func TestDiscover(t *testing.T) {
	sandbox(t)
	now := time.Now()
	repo := testutil.InitRepo(t, "main")
	testutil.GitTestCommit(t, repo)
	linkedA := fs.Canonical(filepath.Join(filepath.Dir(repo), "linked-a"))
	linkedB := fs.Canonical(filepath.Join(filepath.Dir(repo), "linked-b"))
	testutil.GitWorktreeAdd(t, repo, linkedA, "feat-a", "refs/heads/main")
	testutil.GitWorktreeAdd(t, repo, linkedB, "feat-b", "refs/heads/main")

	// Inventory: main has config+db, linked-a has mcp, linked-b has none.
	testutil.WriteFile(t, filepath.Join(repo, harness.ChunkhoundConfigFile), "{}", 0o644)
	testutil.WriteFile(t, harness.ChunkhoundDBPath(repo), "db", 0o644)
	testutil.WriteFile(t, filepath.Join(linkedA, agent.ProjectMCPFile), "{}", 0o644)
	mkSession(t, repo, "main-s", now.Add(-3*time.Hour))
	mkSession(t, linkedA, "a-s", now.Add(-time.Hour))
	mkSession(t, linkedB, "b-s", now.Add(-2*time.Hour))

	// Pin non-session activity old so the sessions above decide ordering.
	for _, p := range []string{repo, linkedA, linkedB} {
		backdateGitActivity(t, p, now.Add(-10*time.Hour))
	}
	setMtime(t, filepath.Join(repo, harness.ChunkhoundConfigFile), now.Add(-10*time.Hour))
	setMtime(t, harness.ChunkhoundDBPath(repo), now.Add(-10*time.Hour))
	setMtime(t, filepath.Join(linkedA, agent.ProjectMCPFile), now.Add(-10*time.Hour))

	wts, _, err := discover(repo, nil, false, time.Now())
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	wantOrder := []string{fs.Canonical(repo), linkedA, linkedB}
	if len(wts) != len(wantOrder) {
		t.Fatalf("discover returned %d worktrees, want %d", len(wts), len(wantOrder))
	}
	for i, p := range wantOrder {
		if wts[i].Path != p {
			t.Fatalf("order[%d] = %q, want %q", i, wts[i].Path, p)
		}
	}
	if !wts[0].Main || wts[1].Main || wts[2].Main {
		t.Fatalf("Main flag = %v/%v/%v, want true/false/false", wts[0].Main, wts[1].Main, wts[2].Main)
	}
	if wts[0].Caps["chunkhound"] != core.CapPresent || wts[0].Caps["mcp"] != core.CapAbsent {
		t.Fatalf("main inventory = %v", wts[0].Caps)
	}
	if wts[1].Caps["mcp"] != core.CapPresent || wts[1].Caps["chunkhound"] != core.CapAbsent {
		t.Fatalf("linked-a inventory = %v", wts[1].Caps)
	}
	if wts[2].Caps["chunkhound"] != core.CapAbsent || wts[2].Caps["mcp"] != core.CapAbsent {
		t.Fatalf("linked-b must have empty inventory: %v", wts[2].Caps)
	}
}

// TestDiscoverUpstreamsUnavailableReachesNotice pins that when BranchUpstreams
// fails, discovery degrades instead of aborting, and the warning must travel
// through the renderer's persistent notice path. A raw stderr write during the
// renderer is overwritten by the next frame — the warning would vanish.
func TestDiscoverUpstreamsUnavailableReachesNotice(t *testing.T) {
	sandbox(t)
	repo := testutil.InitRepo(t, "main")
	testutil.GitTestCommit(t, repo)
	// A corrupt packed-refs makes for-each-ref fail while `worktree list` still
	// succeeds, so the BranchUpstreams error path is reachable with real git and
	// no stub.
	testutil.WriteFile(t, filepath.Join(repo, ".git", "packed-refs"), "garbage\n", 0o644)

	events := make(chan progressEvent, 64)
	p := &progress{ctx: context.Background(), events: events}
	if _, _, err := discover(repo, p, false, time.Now()); err != nil {
		t.Fatalf("discover must degrade on a bad upstream query, not fail: %v", err)
	}
	close(events)
	var notices []string
	for ev := range events {
		if ev.kind == evNotice {
			notices = append(notices, ev.text)
		}
	}
	if got := countNotices(notices, "upstreams unavailable"); got != 1 {
		t.Fatalf("upstreams-unavailable notices = %d (%v), want exactly 1", got, notices)
	}

	stderr := captureStderr(t, func() {
		if _, _, err := discover(repo, nil, false, time.Now()); err != nil {
			t.Fatalf("discover(nil progress): %v", err)
		}
	})
	if !strings.Contains(stderr, "upstreams unavailable") {
		t.Fatalf("nil progress must warn on stderr: %q", stderr)
	}
}

// TestBuildWorktreeMCPFiles proves each recognized MCP config lights the
// mcp integration equally, plus the harness capability that owns it, keyed off
// mcpConfigFiles as the SSOT. Pinning the exact light-up pairs catches a swap
// that an "either capability" check would miss.
func TestBuildWorktreeMCPFiles(t *testing.T) {
	empty := buildWorktree(git.Worktree{Path: t.TempDir(), Main: true}, agent.SessionIndex{}, nil, nil, nil, time.Now())
	for _, c := range harness.Capabilities() {
		if empty.Caps[c.ID()] != core.CapAbsent {
			t.Fatalf("empty root: %s = %v, want absent", c.ID(), empty.Caps[c.ID()])
		}
	}
	// Every MCP config lights mcp; it also lights the harness that reads it.
	owners := map[string][]string{agent.ProjectMCPFile: {"mcp"}, agent.PiNativeMCPFile: {"mcp", "pi"}}
	for _, rel := range harness.MCPConfigFiles() {
		t.Run(rel, func(t *testing.T) {
			want, ok := owners[rel]
			if !ok {
				t.Fatalf("no capability light-up pinned for %s", rel)
			}
			root := t.TempDir()
			testutil.WriteFile(t, filepath.Join(root, rel), "{}", 0o644)
			w := buildWorktree(git.Worktree{Path: root, Main: true}, agent.SessionIndex{}, nil, nil, nil, time.Now())
			for _, c := range []string{"mcp", "pi"} {
				wantState := core.CapAbsent
				if slices.Contains(want, c) {
					wantState = core.CapPresent
				}
				if w.Caps[c] != wantState {
					t.Fatalf("%s: %s = %v, want %v", rel, c, w.Caps[c], wantState)
				}
			}
		})
	}
}

// TestDisplayPath pins the only user-visible path rewrite: $HOME becomes ~.
func TestDisplayPath(t *testing.T) {
	home := t.TempDir()
	setHomeEnv(t, home)
	sep := string(os.PathSeparator)
	cases := []struct{ in, want string }{
		{home, "~"},
		{home + sep + "repo", "~" + sep + "repo"},
		{home + "x" + sep + "repo", home + "x" + sep + "repo"},
		{sep + "elsewhere", sep + "elsewhere"},
	}
	for _, tc := range cases {
		if got := core.DisplayPath(tc.in); got != tc.want {
			t.Errorf("displayPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestPrintTable(t *testing.T) {
	headers := []string{"A", "BB"}
	rows := [][]string{{"x", "y"}, {"long", "z"}}
	out := captureStdout(t, func() { emitSizedGrid(headers, rows, colorAuto, nil, nil, 0) })
	want := "A     BB\nx     y\nlong  z\n"
	if out != want {
		t.Fatalf("emitSizedGrid = %q, want %q", out, want)
	}
}

// TestStatusHeadersSSOT pins the status header literal and proves the shrink
// policy is derived from the same registry: a rename or a new rank cannot pass
// without updating this contract.
func TestStatusHeadersSSOT(t *testing.T) {
	want := []string{"PATH", "BRANCH", "UPSTREAM", "LAST USED", "AGE", "ACTIVE", "COST", "STATUS", "TEMP", "INTEGRATIONS"}
	if !slices.Equal(columnHeaders(statusColumns), want) {
		t.Fatalf("status headers = %v, want %v", columnHeaders(statusColumns), want)
	}
	// The fit order production derives for this table is a contract, not an
	// implementation detail. Optional data (INTEGRATIONS) and identity give up
	// width first; unelidable measurements drop whole before they are ever cut.
	registry := columnRegistry()
	priority := dynamicShrinkPriority(want, registry)
	wantShrink := []string{"INTEGRATIONS", "PATH", "UPSTREAM", "BRANCH", "LAST USED", "AGE", "ACTIVE", "COST"}
	if !slices.Equal(priority, wantShrink) {
		t.Errorf("shrink priority = %v, want %v", priority, wantShrink)
	}
	// Every column a grid uses must be registered in allColumns, or it silently
	// escapes the shared shrink policy.
	registered := map[string]bool{}
	for _, c := range allColumns() {
		registered[c.header] = true
	}
	for _, cols := range [][]worktreeColumn{statusColumns, gcPickerColumns, detailColumns()} {
		for _, c := range cols {
			if !registered[c.header] {
				t.Errorf("column %q is used by a grid but missing from allColumns", c.header)
			}
		}
	}
}

// TestWideColumnsShareCorePrefix pins that --wide reuses the shared core
// prefix, so a new core column can never silently vanish from the wide view.
func TestWideColumnsShareCorePrefix(t *testing.T) {
	want := columnHeaders(coreColumns)
	wide := columnHeaders(statusColumnsFor(true))
	if len(wide) < len(want) || !slices.Equal(wide[:len(want)], want) {
		t.Fatalf("--wide core prefix = %v, want %v", wide, want)
	}
}

// TestWideColumnsShrinkable pins that --wide capability columns participate in
// the shrink policy: they are in the column registry, have a shrink rank, and
// appear in the dynamic shrink priority alongside core columns.
func TestWideColumnsShrinkable(t *testing.T) {
	wideCols := statusColumnsFor(true)
	registry := columnRegistry()
	for _, c := range wideCols {
		if _, ok := registry[c.header]; !ok {
			t.Errorf("--wide column %q is not in columnRegistry", c.header)
		}
	}
	// Capability columns must have a shrink rank so they elide in narrow
	// terminals instead of overflowing the budget.
	for _, c := range harness.Capabilities() {
		col := capabilityColumn(c)
		if col.shrinkRank == 0 {
			t.Errorf("capability column %q has shrinkRank 0 (pinned); want > 0", col.header)
		}
		if _, ok := registry[col.header]; !ok {
			t.Errorf("capability column %q is not in columnRegistry", col.header)
		}
	}
	// Dynamic shrink priority must include capability columns when present.
	headers := columnHeaders(wideCols)
	priority := dynamicShrinkPriority(headers, registry)
	for _, c := range harness.Capabilities() {
		if !slices.Contains(priority, strings.ToUpper(c.ID())) {
			t.Errorf("capability column %q not in dynamic shrink priority", strings.ToUpper(c.ID()))
		}
	}
}

// TestRenderGridMatchesEmitGrid pins the extraction: emitGrid's bytes must
// equal the shared grid engine's header+body rejoined under a no-color profile.
func TestRenderGridMatchesEmitGrid(t *testing.T) {
	headers := []string{"A", "BB", "CCC"}
	rows := [][]string{{"x", "yy", "zzz"}, {"longer", "y", "z"}}
	out := captureStdout(t, func() { emitSizedGrid(headers, rows, colorNever, nil, []string{"CCC"}, 0) })
	header, body := renderGrid(sizedGrid(headers, rows, 0, []string{"CCC"}))
	if got := gridString(header, body) + "\n"; got != out {
		t.Fatalf("renderGrid = %q, emitSizedGrid = %q", got, out)
	}
}

// TestPrintStatusTableFits proves the whole status table honors a pinned budget
// end to end, and that displayPath runs before width budgeting.
func TestPrintStatusTableFits(t *testing.T) {
	home := t.TempDir()
	setHomeEnv(t, home)
	wts := []core.Worktree{{
		Path:   filepath.Join(home, "very", "long", "checkout", "that", "never", "ends", "repo"),
		Branch: "feature/a-rather-long-branch-name", LastUsed: time.Now(),
		Upstream: git.Upstream{Short: "origin/feature/a-rather-long-branch-name", Remote: "origin", Ref: "refs/heads/x"},
		Caps:     map[string]core.CapState{"chunkhound": core.CapPresent, "mcp": core.CapPresent},
	}}
	out := captureStdout(t, func() {
		printStatusTable(fitTable(statusColumns, wts, columnContext{now: at(0), ttl: 10 * time.Hour}, 80), colorNever, nil)
	})
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if w := dispWidth(line); w > 80 {
			t.Errorf("line exceeds 80 cells: %d\n%q", w, line)
		}
	}
	if !strings.Contains(out, "…") {
		t.Fatalf("long path must be middle-elided:\n%s", out)
	}
	if strings.Contains(out, home) {
		t.Fatalf("displayPath must rewrite $HOME before budgeting:\n%s", out)
	}
	if !strings.Contains(out, "~") {
		t.Fatalf("displayPath must produce ~ in output:\n%s", out)
	}
}

// narrowCostWorktree is one priced worktree with long identity cells, so every
// narrow budget must squeeze the table.
func narrowCostWorktree(home string, now time.Time) []core.Worktree {
	return []core.Worktree{{
		Path:     filepath.Join(home, "Documents", "GitHub", "project"),
		Branch:   "feat/cost-tracking",
		LastUsed: now,
		Created:  now.Add(-72 * time.Hour),
		Usage:    fixtureUsage(),
	}}
}

// TestStatusNarrowKeepsCostColumns pins the elision-order fix at every narrow
// budget: identity columns give up width first, the AGE, ACTIVE and COST
// headers survive whole while the budget allows, no line exceeds the budget,
// no slivers render, and a dropped cost column is disclosed on stderr.
func TestStatusNarrowKeepsCostColumns(t *testing.T) {
	home := t.TempDir()
	setHomeEnv(t, home)
	now := at(0)
	wts := narrowCostWorktree(home, now)
	for _, width := range []int{80, 60, 40} {
		t.Run(fmt.Sprintf("%d", width), func(t *testing.T) {
			var errOut string
			out := captureStdout(t, func() {
				errOut = captureStderr(t, func() {
					printStatusTable(fitTable(statusColumns, wts, columnContext{now: now, ttl: 10 * time.Hour}, width), colorNever, nil)
				})
			})
			headerLine, _, _ := strings.Cut(out, "\n")
			for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
				if w := dispWidth(line); w > width {
					t.Errorf("line exceeds %d cells: %d\n%q", width, w, line)
				}
			}
			headers := columnHeaders(statusColumns)
			rows := gridRows(statusColumns, wts, columnContext{now: now, ttl: 10 * time.Hour})
			widths := columnWidths(headers, rows, width)
			idx := headerIndex(headers)
			assertWithin(t, widths, width)
			assertNoSlivers(t, headers, widths)
			for _, h := range []string{"AGE", "ACTIVE", "COST"} {
				if widths[idx[h]] == 0 {
					if !strings.Contains(errOut, h) {
						t.Errorf("dropped %s is not disclosed on stderr: %q", h, errOut)
					}
					continue
				}
				if !strings.Contains(headerLine, h) {
					t.Errorf("header %q missing at %d cols:\n%s", h, width, out)
				}
			}
		})
	}
}

// narrowProvenPairWorktree is one priced worktree billing through a proven
// subscription, with long identity cells so every narrow budget must squeeze
// the table. It returns the worktree and the COST and LIST values the render
// must show. The caller needs no credential setup: the exact case goes through
// the real Pi parser and the real proof (openai-codex bills OAuth-only), while
// the estimated variant widens the list value through the fold contract
// directly. sandbox sets HOME, so the proof reads real files.
func narrowProvenPairWorktree(t *testing.T, now time.Time, estimated bool) ([]core.Worktree, string, string) {
	t.Helper()
	env := sandbox(t)
	cost, list := "$0.00", "$41.20"
	var u core.WorktreeUsage
	if estimated {
		list = "~$41.20"
		addSession(&u, "pi", []agent.UsageEvent{{At: now, Model: "m"}}, func(agent.UsageEvent) usage.PricedEvent {
			var l, billed core.Money
			l.AddEstimated(41.20, core.CauseCacheWrite)
			billed.AddKnown(0)
			return usage.NewPricedEvent(core.CostPair{List: l, Billed: billed, Subscription: true})
		})
	} else {
		u = piUsageOne(t, piProviderLine("openai-codex", 41.20))
	}
	if got := costPairCell(u.Cost()); got != cost+"/"+list {
		t.Fatalf("proven pair = %q, want %q", got, cost+"/"+list)
	}
	return []core.Worktree{{
		Path:     filepath.Join(env.Home, "Documents", "GitHub", "project"),
		Branch:   "feat/cost-tracking",
		LastUsed: now,
		Created:  now.Add(-72 * time.Hour),
		Usage:    &u,
	}}, cost, list
}

// TestStatusNarrowKeepsProvenPrices pins the unelidable-price policy for a
// proven subscription: at every narrow budget the table either keeps the full
// COST and LIST values or drops each column whole with stderr disclosure. A
// middle-cut currency would read as a wrong number, and dropping the
// counterfactual LIST never takes the billed COST beside it with it.
func TestStatusNarrowKeepsProvenPrices(t *testing.T) {
	for _, estimated := range []bool{false, true} {
		wts, cost, list := narrowProvenPairWorktree(t, at(0), estimated)
		t.Run(cost+"/"+list, func(t *testing.T) {
			now := at(0)
			for _, width := range []int{80, 60, 40, 20} {
				t.Run(fmt.Sprintf("%d", width), func(t *testing.T) {
					cols := statusSchema(false, wts)
					var errOut string
					out := captureStdout(t, func() {
						errOut = captureStderr(t, func() {
							printStatusTable(fitTable(cols, wts, columnContext{now: now, ttl: 10 * time.Hour}, width), colorNever, nil)
						})
					})
					for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
						if w := dispWidth(line); w > width {
							t.Errorf("line exceeds %d cells: %d\n%q", width, w, line)
						}
					}
					headers := columnHeaders(cols)
					rows := gridRows(cols, wts, columnContext{now: now, ttl: 10 * time.Hour})
					widths := columnWidths(headers, rows, width)
					idx := headerIndex(headers)
					assertWithin(t, widths, width)
					assertNoSlivers(t, headers, widths)
					assertPricesWholeOrDropped(t, out, errOut, widths, idx, cost, list)
				})
			}
		})
	}
}

// detailHeaderLine returns the breakdown grid's header line, so an alignment
// assertion can read the headers even when the MODEL column was dropped.
func detailHeaderLine(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "TIME") && strings.Contains(line, "COST") {
			return line
		}
	}
	return strings.Split(out, "\n")[0]
}

// assertPricesWholeOrDropped checks both price columns of a rendered table: a
// kept column carries its header and its full value, while a dropped one is
// disclosed on stderr and leaves no fragment behind.
func assertPricesWholeOrDropped(t *testing.T, out, errOut string, widths []int, idx map[string]int, cost, list string) {
	t.Helper()
	for _, col := range []struct{ header, value string }{{"COST", cost}, {"LIST", list}} {
		w := widths[idx[col.header]]
		if w == 0 {
			if !strings.Contains(errOut, col.header) {
				t.Errorf("dropped %s is not disclosed on stderr: %q", col.header, errOut)
			}
			if strings.Contains(out, col.value) {
				t.Errorf("dropped %s still renders %q:\n%s", col.header, col.value, out)
			}
			continue
		}
		if w < dispWidth(col.value) {
			t.Errorf("%s cut to %d cells, narrower than its %d-cell value %q", col.header, w, dispWidth(col.value), col.value)
		}
		if !strings.Contains(out, col.header) || !strings.Contains(out, col.value) {
			t.Errorf("%s kept but its header or %q not rendered whole:\n%s", col.header, col.value, out)
		}
	}
}

// TestStatusNarrowWidthSweep sweeps every budget from 10 to 120 cells, so a
// fit regression between the hand-picked sample widths cannot hide. It pins
// the same invariants the sampled narrow tests assert on the wider of the two
// price values (~$41.20): lines fit the budget, no slivers render, and each
// price column renders whole or drops whole with stderr disclosure.
func TestStatusNarrowWidthSweep(t *testing.T) {
	now := at(0)
	wts, cost, list := narrowProvenPairWorktree(t, now, true)
	ctx := columnContext{now: now, ttl: 10 * time.Hour}
	cols := statusSchema(false, wts)
	headers := columnHeaders(cols)
	rows := gridRows(cols, wts, ctx)
	idx := headerIndex(headers)
	for width := 10; width <= 120; width++ {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			var errOut string
			out := captureStdout(t, func() {
				errOut = captureStderr(t, func() {
					printStatusTable(fitTable(cols, wts, columnContext{now: now, ttl: 10 * time.Hour}, width), colorNever, nil)
				})
			})
			for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
				if w := dispWidth(line); w > width {
					t.Errorf("line exceeds %d cells: %d\n%q", width, w, line)
				}
			}
			widths := columnWidths(headers, rows, width)
			assertWithin(t, widths, width)
			assertNoSlivers(t, headers, widths)
			assertPricesWholeOrDropped(t, out, errOut, widths, idx, cost, list)
		})
	}
}

// TestCostLegendDetailMatchesBreakdown pins the legend's agreement with the
// rendered breakdown: the LIST column's explanation appears in the detail
// legend exactly when the breakdown table carries the column. Both derive from
// the single fitDetailBlock that printStatusDetail renders with, so they cannot
// diverge — this test pins that external contract at every width.
func TestCostLegendDetailMatchesBreakdown(t *testing.T) {
	now := at(0)
	env := sandbox(t)
	cur := core.Worktree{
		Path:  filepath.Join(env.Home, "a", "long", "checkout", "path"),
		Usage: subscriptionUsage(now, 41.20),
	}
	wts := []core.Worktree{cur}
	for _, width := range []int{100, 80, 60, 50, 40, 30, 20, 15, 10} {
		t.Run(fmt.Sprintf("%d", width), func(t *testing.T) {
			var out string
			captureStderr(t, func() {
				out = captureStdout(t, func() {
					printStatusDetail(wts, cur.Path, now, colorNever, width, nil)
				})
			})
			headerLine := ""
			for _, line := range strings.Split(out, "\n") {
				if strings.Contains(line, "COST") && strings.Contains(line, "LIST") {
					headerLine = line
					break
				}
			}
			renderedList := headerLine != ""
			// The detail legend's list clause starts with the lowercase label
			// "list =" (wrapping indents continuations past the label), so a
			// line carrying both signals the explanation.
			legendExplains := false
			for _, line := range strings.Split(out, "\n") {
				if strings.Contains(line, listLegend.label) && strings.Contains(line, "=") {
					legendExplains = true
					break
				}
			}
			if renderedList != legendExplains {
				t.Errorf("width %d: breakdown renders LIST=%v but legend mentions list=%v:\n%s", width, renderedList, legendExplains, out)
			}
		})
	}
}

// TestTokenGroupDisclosurePrintsOnce pins the anti-duplicate contract: when the
// breakdown drops the token group at narrow width, the stderr disclosure prints
// exactly once, not twice (once from the legend pass, once from the renderer).
// A count assertion catches the regression where the legend pass discloses the
// drop the renderer already disclosed.
func TestTokenGroupDisclosurePrintsOnce(t *testing.T) {
	now := at(0)
	env := sandbox(t)
	cur := core.Worktree{
		Path:  filepath.Join(env.Home, "a", "long", "checkout", "path"),
		Usage: subscriptionUsage(now, 41.20),
	}
	wts := []core.Worktree{cur}
	errOut := captureStderr(t, func() {
		captureStdout(t, func() {
			fitTable(statusSchema(false, wts), wts, columnContext{now: now, ttl: 10 * time.Hour}, 40).legend()
			printStatusDetail(wts, cur.Path, now, colorNever, 40, nil)
		})
	})
	count := strings.Count(errOut, "terminal too narrow; hid")
	if count != 1 {
		t.Errorf("token group disclosure printed %d times, want 1:\n%s", count, errOut)
	}
}

// TestStatusDetailProvenPricesNarrow pins the breakdown's shared width policy
// for a proven subscription: the block fits the budget and keeps the full COST
// and LIST values while the identity columns give up width first, and each
// price column drops whole with disclosure only when it cannot fit.
func TestStatusDetailProvenPricesNarrow(t *testing.T) {
	env := sandbox(t)
	u := piUsageOne(t, piProviderLine("openai-codex", 41.20))
	const cost, list = "$0.00", "$41.20"
	if got := costPairCell(u.Cost()); got != cost+"/"+list {
		t.Fatalf("proven pair = %q, want %q", got, cost+"/"+list)
	}
	cur := core.Worktree{
		Path:  filepath.Join(env.Home, "a", "very", "long", "checkout", "path", "that", "keeps", "going", "on"),
		Usage: &u,
	}
	for _, width := range []int{80, 60, 40, 20} {
		t.Run(fmt.Sprintf("%d", width), func(t *testing.T) {
			var errOut string
			out := captureStdout(t, func() {
				errOut = captureStderr(t, func() {
					printStatusDetail([]core.Worktree{cur}, cur.Path, at(0), colorNever, width, nil)
				})
			})
			for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
				if w := dispWidth(line); w > width {
					t.Errorf("line exceeds %d cells: %d\n%q", width, w, line)
				}
			}
			// The rendered block is the fitted schema after a token-group drop, so
			// check the final fit: a column the first pass zeroed can return when
			// the dropped group frees enough width.
			f := fitDetailBlock(cur, at(0), width)
			headers := columnHeaders(f.cols)
			widths := columnWidths(headers, f.rows, width)
			assertWithin(t, widths, width)
			assertNoSlivers(t, headers, widths)
			assertPricesWholeOrDropped(t, out, errOut, widths, headerIndex(headers), cost, list)
		})
	}
}

// TestStatusDetailHeadersShareValueEdge pins the alignment contract the split
// exists for: each right-aligned header sits over the right edge of its own
// values, in a mixed table where one model carries a list price and another
// does not. Packing both prices into one cell put the header over the list side
// while every billed value sat at the column's left edge.
func TestStatusDetailHeadersShareValueEdge(t *testing.T) {
	now := at(0)
	env := sandbox(t)
	var u core.WorktreeUsage
	addSession(&u, "pi", []agent.UsageEvent{{At: now, Model: "pair"}}, func(agent.UsageEvent) usage.PricedEvent {
		var list, billed core.Money
		list.AddKnown(41.20)
		billed.AddKnown(0)
		return usage.NewPricedEvent(core.CostPair{List: list, Billed: billed, Subscription: true})
	})
	addSession(&u, "pi", []agent.UsageEvent{{At: now, Model: "solo"}}, func(agent.UsageEvent) usage.PricedEvent {
		var list, billed core.Money
		list.AddKnown(12.34)
		billed.AddKnown(12.34)
		return usage.NewPricedEvent(core.CostPair{List: list, Billed: billed})
	})
	cur := core.Worktree{Path: filepath.Join(env.Home, "wt"), Usage: &u}
	out := captureStdout(t, func() { printStatusDetail([]core.Worktree{cur}, cur.Path, now, colorNever, 0, nil) })
	row := func(name string) string {
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, name) {
				return l
			}
		}
		t.Fatalf("no model row starts with %q:\n%s", name, out)
		return ""
	}
	// endOf is the column just past sub: the shared right edge of a right-aligned
	// column's header and its values.
	endOf := func(line, sub string) int {
		i := strings.Index(line, sub)
		if i < 0 {
			t.Fatalf("%q missing from %q", sub, line)
		}
		return i + len(sub)
	}
	header, pair, solo := detailHeaderLine(out), row("pair"), row("solo")
	for _, c := range []struct {
		name, cell, header string
		row                string
	}{
		{"pair billed", "$0.00", "COST", pair},
		{"solo billed", "$12.34", "COST", solo},
		{"pair list", "$41.20", "LIST", pair},
	} {
		if got, want := endOf(c.row, c.cell), endOf(header, c.header); got != want {
			t.Errorf("%s right edge = %d, %s header right edge = %d\n%s", c.name, got, c.header, want, out)
		}
	}
	if strings.Contains(pair, "/") || strings.Contains(solo, "/") {
		t.Errorf("a cost cell still packs two prices:\n%s", out)
	}
}

// TestStatusDetailSummaryDropsCostWhole pins the summary-block currency rule:
// at width 20 with a long path the fitted value column cannot hold the
// $0.00/$41.20 pair, so the cost row is hidden with disclosure instead of
// rendering a middle-cut $0….20 that reads as a wrong number.
func TestStatusDetailSummaryDropsCostWhole(t *testing.T) {
	env := sandbox(t)
	u := piUsageOne(t, piProviderLine("openai-codex", 41.20))
	cur := core.Worktree{
		Path:  filepath.Join(env.Home, "a", "very", "long", "checkout", "path", "that", "keeps", "going", "on"),
		Usage: &u,
	}
	var errOut string
	out := captureStdout(t, func() {
		errOut = captureStderr(t, func() {
			printStatusDetail([]core.Worktree{cur}, cur.Path, at(0), colorNever, 20, nil)
		})
	})
	if strings.Contains(out, "$0\u2026") || strings.Contains(out, "$0...") {
		t.Fatalf("summary cut the pair instead of hiding it:\n%s", out)
	}
	if !strings.Contains(errOut, "hid cost") {
		t.Fatalf("hidden summary cost is not disclosed on stderr: %q\n%s", errOut, out)
	}
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if w := dispWidth(line); w > 20 {
			t.Errorf("line exceeds 20 cells: %d\n%q", w, line)
		}
	}
}

// TestStatusDetailSummaryDropsRatioGroupWhole pins the ratio group's drop
// policy: one overflowing share hides the whole group (a partial set of shares
// reads as arbitrary), disclosed once on stderr. The labels are literal: the
// rendered text is the user-facing contract, so a label rename in
// detailRatioMeta must fail here, not drift through a shared helper.
func TestStatusDetailSummaryDropsRatioGroupWhole(t *testing.T) {
	u := pricedTokens(core.PromptTokens{Input: 49_500_000, CacheWrite5m: 500_000, Output: 500_000})
	cur := core.Worktree{Path: "/SBX/wt", Usage: u}
	var errOut string
	out := captureStdout(t, func() {
		errOut = captureStderr(t, func() {
			printStatusDetail([]core.Worktree{cur}, cur.Path, at(0), colorNever, 20, nil)
		})
	})
	for _, label := range []string{"total in:out", "cached in:out", "uncached in:out"} {
		if strings.Contains(out, label) {
			t.Errorf("ratio group must drop whole, but %q rendered:\n%s", label, out)
		}
	}
	if want := "hid total in:out, cached in:out, uncached in:out; widen the terminal"; !strings.Contains(errOut, want) {
		t.Errorf("ratio drop is not disclosed with the whole group: %q\nwant %q", errOut, want)
	}
}

// TestStatusDetailFitsNarrowBudget pins the detail block's shared width policy:
// the summary and the breakdown both fit the budget, and the breakdown keeps
// COST while the identity columns give up width first.
func TestStatusDetailFitsNarrowBudget(t *testing.T) {
	cur := core.Worktree{
		Path:  "/SBX/home/a/very/long/checkout/path/that/keeps/going/on",
		Usage: fixtureUsage(),
	}
	for _, width := range []int{80, 60, 40} {
		t.Run(fmt.Sprintf("%d", width), func(t *testing.T) {
			out := captureStdout(t, func() {
				printStatusDetail([]core.Worktree{cur}, cur.Path, at(0), colorNever, width, nil)
			})
			for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
				if w := dispWidth(line); w > width {
					t.Errorf("line exceeds %d cells: %d\n%q", width, w, line)
				}
			}
			if !strings.Contains(out, "COST") || !strings.Contains(out, "$4.00") {
				t.Errorf("cost column lost at %d cols:\n%s", width, out)
			}
		})
	}
}

func TestPrintStatusJSON(t *testing.T) {
	now := at(0)
	ttl := 10 * time.Hour
	last := time.Date(2021, 2, 3, 4, 5, 6, 0, time.UTC)
	wts := []core.Worktree{
		{Path: "/detached", LastUsed: last, Caps: map[string]core.CapState{"chunkhound": core.CapPartial, "mcp": core.CapPresent, "pi": core.CapPresent, "claude": core.CapPresent}},
		{Path: "/main", Branch: "main", Main: true, Temp: true, TempCreated: now, TempTTL: ttl, Caps: map[string]core.CapState{"chunkhound": core.CapPartial}, Upstream: git.Upstream{Short: "origin/main", Remote: "origin", Ref: "refs/heads/main"}},
	}
	out := captureStdout(t, func() {
		if err := printStatusJSON(wts, now, ttl, ""); err != nil {
			t.Errorf("printStatusJSON: %v", err)
		}
	})
	if !strings.Contains(out, `"lastUsed": null`) {
		t.Fatalf("zero LastUsed must serialize as null: %s", out)
	}
	var got []jsonWorktree
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out)
	}
	if len(got) != 2 {
		t.Fatalf("got %d worktrees, want 2", len(got))
	}
	if got[0].Branch != "(detached)" {
		t.Fatalf("detached branch = %q, want (detached)", got[0].Branch)
	}
	if got[0].LastUsed == nil || *got[0].LastUsed != "2021-02-03T04:05:06Z" {
		t.Fatalf("RFC3339 UTC lastUsed = %v, want 2021-02-03T04:05:06Z", got[0].LastUsed)
	}
	if got[0].Status != "UNUSED" {
		t.Fatalf("stale status = %q, want UNUSED", got[0].Status)
	}
	if got[1].LastUsed != nil {
		t.Fatalf("zero LastUsed = %v, want nil", *got[1].LastUsed)
	}
	if !got[1].Main {
		t.Fatalf("Main lost in JSON: %+v", got)
	}
	if got[0].Temp || got[0].ExpiresAt != nil || !got[1].Temp || got[1].ExpiresAt == nil || *got[1].ExpiresAt != formatTempDeadline(wts[1].TempExpiresAt()) {
		t.Fatalf("temp metadata lost in JSON: %+v", got)
	}
	if got[1].Upstream != "origin/main" || got[0].Upstream != "" {
		t.Fatalf("upstream lost in JSON: %+v", got)
	}
	// The integrations contract: present->yes, partial->partial, an applicable
	// absence->-. Expectation is derived from harness.Capabilities() so registering a
	// new integration needs no test edit; the pinned state->word mapping is the
	// contract. wts[0] carries mcp/pi/claude, so they are applicable (not n/a)
	// and read "-" for wts[1].
	integrations := func(state map[string]core.CapState) map[string]string {
		want := make(map[string]string, len(harness.Capabilities()))
		for _, c := range harness.Capabilities() {
			want[c.ID()] = "-"
			switch state[c.ID()] {
			case core.CapPresent:
				want[c.ID()] = "yes"
			case core.CapPartial:
				want[c.ID()] = "partial"
			}
		}
		return want
	}
	wantDetached := integrations(wts[0].Caps)
	wantMain := integrations(wts[1].Caps)
	if !maps.Equal(got[0].Integrations, wantDetached) {
		t.Fatalf("detached integrations = %v, want %v", got[0].Integrations, wantDetached)
	}
	if !maps.Equal(got[1].Integrations, wantMain) {
		t.Fatalf("main integrations = %v, want %v", got[1].Integrations, wantMain)
	}
	// Field names are the script contract: decode to maps and assert the exact
	// key set, which also proves the removed config/db/mcp/mcpNative keys stay
	// gone even when the struct tags follow.
	var raw []map[string]any
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatalf("re-decode JSON: %v", err)
	}
	wantKeys := []string{"ageSeconds", "branch", "cost", "current", "expiresAt", "integrations", "lastUsed", "main", "path", "status", "temp", "upstream"}
	for i, m := range raw {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if !slices.Equal(keys, wantKeys) {
			t.Fatalf("row %d keys = %v, want %v", i, keys, wantKeys)
		}
	}
}

// TestDispatchValidatesColor pins that --color is validated once in
// dispatch, so every subcommand rejects a bogus value as a usage error (exit 2)
// before touching the repo.
func TestDispatchValidatesColor(t *testing.T) {
	for _, cmd := range []string{"status", "add", "delete", "gc", "config"} {
		g := &globals{color: "bogus"}
		if err := dispatch(cmd, g, nil); !isUsage(err) {
			t.Errorf("dispatch(%q, color:bogus) = %v, want usageError", cmd, err)
		}
	}
}

// TestParseSubRejectsInvalidGlobalsAfterSubcommand pins that a bogus global
// placed AFTER the subcommand is validated: subFlags re-binds globals, so the
// value is only visible once parseSub has parsed it.
func TestParseSubRejectsInvalidGlobalsAfterSubcommand(t *testing.T) {
	for _, args := range [][]string{
		{"--color", "bogus"},
		{"--progress", "sometimes"},
	} {
		if err := cmdStatus(&globals{root: t.TempDir()}, args); !isUsage(err) {
			t.Errorf("cmdStatus(%v) = %v, want usageError", args, err)
		}
	}
}

// TestCellTemp pins the shared TEMP cell: a dash for permanent worktrees, the
// compact remaining window while active, "expired" once the window has passed.
func TestCellTemp(t *testing.T) {
	now := tempTestTime
	cases := []struct {
		name string
		w    core.Worktree
		want string
	}{
		{"permanent is dash", core.Worktree{Branch: "main"}, "-"},
		{"active temp shows remaining window", core.Worktree{Temp: true, TempCreated: now.Add(-2 * time.Hour), TempTTL: 3 * time.Hour}, "1h"},
		{"lapsed temp reads expired", core.Worktree{Temp: true, TempCreated: now.Add(-3 * time.Hour), TempTTL: time.Hour}, "expired"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cellTemp(tc.w, columnContext{now: now}); got != tc.want {
				t.Fatalf("cellTemp = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTempDeadlineStatusAndSelectionAgree(t *testing.T) {
	w := core.Worktree{Temp: true, TempCreated: tempTestTime, LastUsed: tempTestTime.Add(time.Second), TempTTL: 1500 * time.Millisecond}
	deadline := tempTestTime.Add(2500 * time.Millisecond)
	if got := w.TempExpiresAt(); !got.Equal(deadline) {
		t.Fatalf("deadline = %s, want %s", got, deadline)
	}
	if w.Unused(deadline, time.Hour) || !w.Unused(deadline.Add(time.Nanosecond), time.Hour) {
		t.Fatal("status and selection disagree at the fractional deadline")
	}
}

// TestBuildWorktreeInvalidTempTTL pins the defensive skip: a record with an
// unparsable TTL must not mark the worktree temp, even if the store bypassed
// decode validation.
func TestBuildWorktreeInvalidTempTTL(t *testing.T) {
	_, path, w := identityCheckout(t)
	temps := mustReadTempStore(t)
	rec := temps[w.Path]
	rec.TTL = "bogus"
	temps[w.Path] = rec
	w = core.Worktree{Path: fs.Canonical(path), Branch: w.Branch}
	warnings := captureStderr(t, func() { applyTempRecord(&w, temps, nil) })
	if !strings.Contains(warnings, "treating as permanent") {
		t.Fatalf("invalid TTL must warn: %s", warnings)
	}
	if w.Temp {
		t.Fatalf("invalid TTL record marked temp: %+v", w)
	}
}

// TestGCPickerExcludesIntegrations pins that the gc picker never shows the
// INTEGRATIONS column: the picker builds columnContext without active, so the
// grouped cell would misreport every worktree as "-".
func TestGCPickerExcludesIntegrations(t *testing.T) {
	for _, c := range gcPickerColumns {
		if c.header == colIntegrations.header {
			t.Fatalf("gcPickerColumns must not contain %q", colIntegrations.header)
		}
	}
}

// TestWideColumnOrder pins the --wide column order: project integrations first
// (chunkhound, mcp), then agents in agents() order (pi, claude).
func TestWideColumnOrder(t *testing.T) {
	wide := statusColumnsFor(true)
	var headers []string
	for _, c := range wide {
		headers = append(headers, c.header)
	}
	core := columnHeaders(coreColumns)
	if len(headers) < len(core) || !slices.Equal(headers[:len(core)], core) {
		t.Fatalf("--wide core prefix = %v, want %v", headers[:len(core)], core)
	}
	var caps []string
	for _, c := range harness.Capabilities() {
		caps = append(caps, strings.ToUpper(c.ID()))
	}
	for i, want := range caps {
		if headers[len(core)+i] != want {
			t.Fatalf("--wide cap[%d] = %q, want %q", i, headers[len(core)+i], want)
		}
	}
}

// TestStatusColumnsForNoAliasing pins that the default schema is never returned
// by reference: callers must not be able to mutate the global statusColumns.
func TestStatusColumnsForNoAliasing(t *testing.T) {
	got := statusColumnsFor(false)
	got[0] = worktreeColumn{header: "PAD"}
	fresh := columnHeaders(statusColumns)
	if !slices.Equal(fresh, columnHeaders(statusColumnsFor(false))) {
		t.Fatalf("statusColumns mutated: %v", fresh)
	}
	if fresh[0] == "PAD" {
		t.Fatalf("fresh schema carries mutation: %v", fresh)
	}
}

// TestRenderStatusNarrowDisclosesEachHiddenHeaderOnce pins the per-run
// dedupe contract: a header hidden by the table grid and again by the detail
// block warns once, not once per grid. At COLUMNS=10 the LIST column drops in
// both grids, so without the shared seen set its disclosure appears twice.
func TestRenderStatusNarrowDisclosesEachHiddenHeaderOnce(t *testing.T) {
	now := at(0)
	env := sandbox(t)
	cur := core.Worktree{
		Path:  filepath.Join(env.Home, "a", "long", "checkout", "path"),
		Usage: subscriptionUsage(now, 41.20),
	}
	wts := []core.Worktree{cur}
	t.Setenv("COLUMNS", "10")
	var out, errOut string
	out = captureStdout(t, func() {
		errOut = captureStderr(t, func() {
			renderStatus(workspace{wts: wts, ttl: 10 * time.Hour}, false, now, cur.Path, colorNever)
		})
	})
	if strings.Contains(out, "warning:") {
		t.Errorf("stdout must stay machine-clean, got a warning line:\n%s", out)
	}
	const marker = "terminal too narrow; hid "
	warns := 0
	warned := map[string]int{}
	for _, line := range strings.Split(errOut, "\n") {
		i := strings.Index(line, marker)
		if i < 0 {
			continue
		}
		warns++
		rest := line[i+len(marker):]
		for _, h := range strings.Split(strings.Split(rest, ";")[0], ", ") {
			warned[h]++
		}
	}
	if warns < 2 {
		t.Fatalf("expected multiple narrow-width disclosures, got %d:\n%s", warns, errOut)
	}
	for h, n := range warned {
		if n != 1 {
			t.Errorf("hidden header %q disclosed %d times, want 1:\n%s", h, n, errOut)
		}
	}
}
