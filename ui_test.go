package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"wtm/internal/core"
)

// ui_test.go — pure width-budget and color contracts for ui.go. No TTY, no clock.

func statusHeaders() []string { return columnHeaders(statusColumns) }

// emitSizedGrid renders a width-fitted table through the production pipeline; it
// replaces the deleted printTable as the test-only convenience for asserting
// rendered table bytes.
func emitSizedGrid(headers []string, rows [][]string, colorMode string, render cellRenderer, rightAlign []string, budget int) {
	h, r, w, a := sizedGrid(headers, rows, budget, rightAlign)
	emitGrid(h, r, w, a, colorMode, render)
}

func TestWidthBudget(t *testing.T) {
	cases := []struct {
		name    string
		columns string
		want    int
	}{
		{"COLUMNS wins", "80", 80},
		{"invalid COLUMNS falls back", "abc", 0},
		{"zero COLUMNS falls back", "0", 0},
		{"negative COLUMNS falls back", "-5", 0},
		{"unset COLUMNS falls back", "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("COLUMNS", tc.columns)
			var got int
			// captureStdout swaps in a pipe, so the TTY fallback must yield 0
			// regardless of the terminal `go test` happens to run in.
			captureStdout(t, func() { got = widthBudget() })
			if got != tc.want {
				t.Errorf("widthBudget() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestMiddleElide(t *testing.T) {
	cases := []struct {
		name string
		in   string
		w    int
		want string
	}{
		{"fits unchanged", "hello", 5, "hello"},
		{"room to spare unchanged", "hello", 10, "hello"},
		{"ascii middle cut", "hello", 4, "h…lo"},
		{"width one", "hello", 1, "…"},
		{"zero width", "hello", 0, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := middleElide(tc.in, tc.w); got != tc.want {
				t.Errorf("middleElide(%q, %d) = %q, want %q", tc.in, tc.w, got, tc.want)
			}
		})
	}
	// Wide graphemes must never let an elision blow the budget.
	wide := "日本語のとても長いパス🎉"
	for w := 1; w <= 20; w++ {
		if got := dispWidth(middleElide(wide, w)); got > w {
			t.Errorf("middleElide(%q, %d) width = %d, want <= %d", wide, w, got, w)
		}
	}
}

// statusRow builds a status row from header names, so a schema change never
// silently misaligns a fixture.
func statusRow(values map[string]string) []string {
	headers := statusHeaders()
	row := make([]string, len(headers))
	for i, h := range headers {
		row[i] = values[h]
	}
	return row
}

func headerIndex(headers []string) map[string]int {
	m := make(map[string]int, len(headers))
	for i, h := range headers {
		m[h] = i
	}
	return m
}

func TestColumnWidths(t *testing.T) {
	headers := statusHeaders()
	rows := [][]string{statusRow(map[string]string{
		"PATH":         "/a/very/long/checkout/path/that/keeps/going/on",
		"BRANCH":       "feature/a-rather-long-branch",
		"UPSTREAM":     "origin/feature/a-rather-long-branch",
		"LAST USED":    "2020-01-01",
		"AGE":          "12d",
		"ACTIVE":       "8h 20m",
		"COST":         "$41.20",
		"STATUS":       "UNUSED",
		"INTEGRATIONS": "ch mc",
	})}
	natural := naturalWidths(headers, rows)
	naturalTotal := lineWidth(natural)
	idx := headerIndex(headers)

	t.Run("budget zero is natural", func(t *testing.T) {
		assertWidths(t, columnWidths(headers, rows, 0), natural)
	})
	t.Run("generous budget is natural", func(t *testing.T) {
		assertWidths(t, columnWidths(headers, rows, naturalTotal+40), natural)
	})
	t.Run("identity columns shrink before the cost columns", func(t *testing.T) {
		budget := naturalTotal - 2
		got := columnWidths(headers, rows, budget)
		assertWithin(t, got, budget)
		assertPinned(t, headers, got, natural)
		assertNoSlivers(t, headers, got)
		if got[idx["PATH"]] >= natural[idx["PATH"]] {
			t.Errorf("PATH must give up width first: got %d, natural %d", got[idx["PATH"]], natural[idx["PATH"]])
		}
		for _, h := range []string{"AGE", "ACTIVE", "COST"} {
			if got[idx[h]] != natural[idx[h]] {
				t.Errorf("%s must not shrink while PATH has room: got %d, natural %d", h, got[idx[h]], natural[idx[h]])
			}
		}
	})
	t.Run("cost columns keep their header floor", func(t *testing.T) {
		registry := columnRegistry()
		identitySlack := 0
		for _, h := range []string{"PATH", "UPSTREAM", "BRANCH", "LAST USED"} {
			identitySlack += natural[idx[h]] - registry[h].floor
		}
		budget := naturalTotal - identitySlack - 2
		got := columnWidths(headers, rows, budget)
		assertWithin(t, got, budget)
		assertPinned(t, headers, got, natural)
		assertNoSlivers(t, headers, got)
		for _, h := range []string{"PATH", "UPSTREAM", "BRANCH"} {
			if got[idx[h]] != registry[h].floor {
				t.Errorf("%s = %d, want floor %d", h, got[idx[h]], registry[h].floor)
			}
		}
		for _, h := range []string{"AGE", "ACTIVE", "COST"} {
			if got[idx[h]] < dispWidth(h) {
				t.Errorf("%s = %d, narrower than its header %d", h, got[idx[h]], dispWidth(h))
			}
		}
		assertWholeOrDropped(t, headers, got, natural, "LAST USED", "AGE", "ACTIVE", "COST", "INTEGRATIONS")
	})
	t.Run("tight budget drops whole columns, never slivers", func(t *testing.T) {
		got := columnWidths(headers, rows, 45)
		assertWithin(t, got, 45)
		assertPinned(t, headers, got, natural)
		assertNoSlivers(t, headers, got)
	})
}

// TestColumnWidthsNarrowBudgets pins the fit contract at every narrow
// terminal: optional columns drop whole first, identity columns yield next,
// measurement columns survive whole while kept, lines fit, and no slivers ever
// render.
func TestColumnWidthsNarrowBudgets(t *testing.T) {
	headers := statusHeaders()
	rows := [][]string{statusRow(map[string]string{
		"PATH":         "/a/very/long/checkout/path/that/keeps/going/on",
		"BRANCH":       "feature/a-rather-long-branch",
		"UPSTREAM":     "origin/feature/a-rather-long-branch",
		"LAST USED":    "2020-01-01",
		"AGE":          "12d",
		"ACTIVE":       "8h 20m",
		"COST":         "$41.20",
		"STATUS":       "UNUSED",
		"INTEGRATIONS": "ch mc",
	})}
	idx := headerIndex(headers)
	natural := naturalWidths(headers, rows)
	for _, budget := range []int{80, 60, 40} {
		t.Run(fmt.Sprintf("%d", budget), func(t *testing.T) {
			got := columnWidths(headers, rows, budget)
			assertWithin(t, got, budget)
			assertPinned(t, headers, got, natural)
			assertNoSlivers(t, headers, got)
			for _, h := range []string{"LAST USED", "AGE", "ACTIVE", "COST", "INTEGRATIONS"} {
				if got[idx[h]] > 0 && got[idx[h]] < dispWidth(h) {
					t.Errorf("%s = %d, narrower than its %d-cell header", h, got[idx[h]], dispWidth(h))
				}
			}
			assertWholeOrDropped(t, headers, got, natural, "LAST USED", "AGE", "ACTIVE", "COST", "INTEGRATIONS")
		})
	}
}

func TestElideCells(t *testing.T) {
	headers := statusHeaders()
	rows := [][]string{statusRow(map[string]string{
		"PATH":         "/a/very/long/checkout/path",
		"BRANCH":       "feature/x",
		"UPSTREAM":     "origin/x",
		"LAST USED":    "2020-01-01",
		"AGE":          "12d",
		"ACTIVE":       "8h 20m",
		"COST":         "$41.20",
		"STATUS":       "UNUSED",
		"INTEGRATIONS": "ch mc",
	})}
	widths := naturalWidths(headers, rows)
	widths[0] = 10
	gotHeaders, gotRows := elideCells(headers, rows, widths)
	if got := dispWidth(gotHeaders[0]); got > 10 {
		t.Errorf("header width = %d, want <= 10", got)
	}
	path := gotRows[0][0]
	if got := dispWidth(path); got > 10 {
		t.Errorf("elided PATH width = %d, want <= 10", got)
	}
	if !strings.Contains(path, "…") {
		t.Errorf("elided PATH %q must carry a middle ellipsis", path)
	}
	if gotRows[0][1] != "feature/x" {
		t.Errorf("fitting cell changed: %q", gotRows[0][1])
	}
}

func TestResolveColorMode(t *testing.T) {
	cases := []struct {
		name  string
		mode  string
		isTTY bool
		env   map[string]string
		want  colorprofile.Profile
	}{
		{"always forces truecolor off a tty", colorAlways, false, nil, colorprofile.TrueColor},
		{"never disables on a tty", colorNever, true, nil, colorprofile.NoTTY},
		{"no_color on a tty keeps decoration", colorAuto, true, map[string]string{"NO_COLOR": "1"}, colorprofile.ASCII},
		{"no_color off a tty is plain", colorAuto, false, map[string]string{"NO_COLOR": "1"}, colorprofile.NoTTY},
		{"no_color wins over force_color", colorAuto, false, map[string]string{"NO_COLOR": "1", "FORCE_COLOR": "1"}, colorprofile.NoTTY},
		{"force_color forces at least ansi", colorAuto, false, map[string]string{"FORCE_COLOR": "1"}, colorprofile.ANSI},
		{"cliclor zero disables", colorAuto, false, map[string]string{"CLICOLOR": "0"}, colorprofile.NoTTY},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearColorEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			var got colorprofile.Profile
			// captureStdout swaps in a pipe so capability detection is deterministic.
			captureStdout(t, func() { got = resolveColorMode(tc.mode, tc.isTTY) })
			if got != tc.want {
				t.Errorf("resolveColorMode(%q, %v) = %v, want %v", tc.mode, tc.isTTY, got, tc.want)
			}
		})
	}
}

func clearColorEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"NO_COLOR", "FORCE_COLOR", "CLICOLOR", "CLICOLOR_FORCE", "TERM", "COLORTERM"} {
		t.Setenv(k, "")
	}
}

func TestStatusCellStyle(t *testing.T) {
	// The production renderer is the single source of truth for the header→style
	// mapping; asserting on its rendered bytes means a style regression cannot
	// hide behind a test-only dispatch.
	render := statusCellRenderer(columnRegistry())
	cases := []struct {
		header, value string
		bold, faint   bool
		fg            int // ANSI SGR foreground code; 0 = none
	}{
		{"STATUS", "ACTIVE", true, false, 32},
		{"STATUS", "UNUSED", false, false, 33},
		{"CHUNKHOUND", "yes", false, false, 32},
		{"CHUNKHOUND", "partial", false, false, 33},
		{"MCP", "-", false, true, 0},
		{"MCP", "n/a", false, true, 0},
		{"INTEGRATIONS", "ch mc", false, false, 32},
		{"UPSTREAM", "origin/feat", false, false, 32},
		{"UPSTREAM", "-", false, true, 0},
		{"BRANCH", "(detached)", false, true, 0},
		{"BRANCH", "main", false, false, 0},
		{"LAST USED", "never", false, true, 0},
		{"COST", "unknown", false, true, 0},
		{"COST", "-", false, true, 0},
		{"COST", "$4.00", false, false, 0},
		{"PATH", "/x", false, false, 0},
	}
	for _, tc := range cases {
		attrs := cellAttrs(render(tc.header, tc.value))
		if attrs[1] != tc.bold || attrs[2] != tc.faint {
			t.Errorf("render(%q, %q) bold=%v faint=%v, want %v/%v",
				tc.header, tc.value, attrs[1], attrs[2], tc.bold, tc.faint)
		}
		if tc.fg != 0 {
			if !attrs[tc.fg] {
				t.Errorf("render(%q, %q) missing foreground %d, attrs=%v", tc.header, tc.value, tc.fg, attrs)
			}
		} else {
			for c := 30; c <= 37; c++ {
				if attrs[c] {
					t.Errorf("render(%q, %q) unexpected foreground %d, attrs=%v", tc.header, tc.value, c, attrs)
				}
			}
		}
	}
}

// cellAttrs extracts the ANSI SGR attribute codes present in a rendered cell,
// e.g. 1=bold, 2=faint, 32=green foreground. Used to assert style rules on the
// production renderer's output.
func cellAttrs(s string) map[int]bool {
	attrs := make(map[int]bool)
	for _, seq := range strings.Split(s, "\x1b[")[1:] {
		end := strings.IndexByte(seq, 'm')
		if end < 0 {
			continue
		}
		for _, p := range strings.Split(seq[:end], ";") {
			if n, err := strconv.Atoi(p); err == nil {
				attrs[n] = true
			}
		}
	}
	return attrs
}

// TestLegendStyleFollowsProfile pins the shared legend treatment: the legend is
// dim on a color terminal and byte-plain when color is off, so a legend never
// pollutes pipes or goldens.
func TestLegendStyleFollowsProfile(t *testing.T) {
	const line = "tokens: a = b"
	colored := captureStdout(t, func() { printLegend([]string{line}, colorAlways) })
	if !strings.Contains(colored, "\x1b[2m") {
		t.Fatalf("legend is not dim with --color=always: %q", colored)
	}
	if plain := captureStdout(t, func() { printLegend([]string{line}, colorNever) }); plain != line+"\n" {
		t.Fatalf("legend must be byte-plain with --color=never: %q", plain)
	}
}

// TestGroupedCellColors pins the grouped cell's semantic palette per token:
// present green, partial yellow, absent faint. The plain goldens pin the
// tokens; this pins the color branch that no golden exercises.
func TestGroupedCellColors(t *testing.T) {
	cases := []struct{ name, value, escape string }{
		{"present", "chunk mcp", "\x1b[32m"},
		{"partial", "chunk~", "\x1b[33m"},
		{"absent", "-", "\x1b[2m"},
	}
	render := statusCellRenderer(columnRegistry())
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := render(colIntegrations.header, tc.value)
			if !strings.Contains(got, tc.escape) {
				t.Fatalf("render(%q) = %q, want escape %q", tc.value, got, tc.escape)
			}
		})
	}
}

// TestStyledCellsStripToPlain pins the color contract: styling is pure
// reinforcement, so stripping ANSI must reproduce the plain cell exactly.
func TestStyledCellsStripToPlain(t *testing.T) {
	headers := statusHeaders()
	rows := [][]string{
		statusRow(map[string]string{"PATH": "/SBX/repo", "BRANCH": "main", "UPSTREAM": "origin/main", "LAST USED": "2020-01-01", "AGE": "12d", "ACTIVE": "8h 20m", "COST": "$41.20", "STATUS": "ACTIVE", "TEMP": "-", "INTEGRATIONS": "ch mc"}),
		statusRow(map[string]string{"PATH": "/SBX/wt", "BRANCH": "(detached)", "UPSTREAM": "-", "LAST USED": "never", "AGE": "-", "ACTIVE": "-", "COST": "-", "STATUS": "UNUSED", "TEMP": "expired", "INTEGRATIONS": "-"}),
	}
	_, styled := renderCells(headers, rows, statusCellRenderer(columnRegistry()))
	for r := range rows {
		for c := range rows[r] {
			if got := ansi.Strip(styled[r][c]); got != rows[r][c] {
				t.Errorf("strip(%q) = %q, want %q", styled[r][c], got, rows[r][c])
			}
		}
	}
	idx := headerIndex(headers)
	for r, want := range []string{"ACTIVE", "UNUSED"} {
		if !strings.Contains(styled[r][idx["STATUS"]], "\x1b[") {
			t.Errorf("STATUS %q cell carries no ANSI: %q", want, styled[r][idx["STATUS"]])
		}
	}
	if !strings.Contains(styled[0][idx["INTEGRATIONS"]], "\x1b[") {
		t.Errorf("INTEGRATIONS cell carries no ANSI: %q", styled[0][idx["INTEGRATIONS"]])
	}
}

// TestStyledTableStripsToPlain is the end-to-end color contract: the styled
// table must strip back to the exact plain bytes, including alignment.
func TestStyledTableStripsToPlain(t *testing.T) {
	headers := statusHeaders()
	rows := [][]string{
		statusRow(map[string]string{"PATH": "/SBX/repo", "BRANCH": "main", "UPSTREAM": "origin/main", "LAST USED": "2020-01-01", "AGE": "12d", "ACTIVE": "8h 20m", "COST": "$41.20", "STATUS": "ACTIVE", "TEMP": "-", "INTEGRATIONS": "ch mc"}),
		statusRow(map[string]string{"PATH": "/SBX/wt", "BRANCH": "(detached)", "UPSTREAM": "-", "LAST USED": "never", "AGE": "-", "ACTIVE": "-", "COST": "-", "STATUS": "UNUSED", "TEMP": "expired", "INTEGRATIONS": "-"}),
	}
	widths := naturalWidths(headers, rows)
	aligns := columnAligns(headers, columnRightAligns(statusColumns))
	plain := renderTable(headers, rows, widths, aligns)
	styledHeaders, styledRows := renderCells(headers, rows, statusCellRenderer(columnRegistry()))
	if got := ansi.Strip(renderTable(styledHeaders, styledRows, widths, aligns)); got != plain {
		t.Errorf("stripped styled table differs from plain:\n got: %q\nwant: %q", got, plain)
	}
}

func TestPrintTableRightAlign(t *testing.T) {
	headers := []string{"A", "BB"}
	rows := [][]string{{"x", "y"}}
	// colorNever is NoTTY and the renderer is nil, so the table renders plain.
	out := captureStdout(t, func() { emitSizedGrid(headers, rows, colorNever, nil, []string{"BB"}, 0) })
	want := "A  BB\nx   y\n"
	if out != want {
		t.Fatalf("right-aligned table = %q, want %q", out, want)
	}
}

// TestPrintKeyValues is the key/value block contract: headerless two-column
// layout on the shared two-cell gutter, no trailing padding.
func TestPrintKeyValues(t *testing.T) {
	rows := [][]string{
		{"current worktree", "/SBX/wt"},
		{"age", "6y"},
		{"active time", "45m"},
	}
	out := captureStdout(t, func() { printKeyValues(rows, 1, colorNever, 0) })
	want := "current worktree  /SBX/wt\nage               6y\nactive time       45m\n"
	if out != want {
		t.Fatalf("key/value block = %q, want %q", out, want)
	}
}

// TestPrintKeyValuesStylesTitleAndLabels proves the title carries the title
// style, the other labels faint, and the styling strips back to the exact plain
// bytes.
func TestPrintKeyValuesStylesTitleAndLabels(t *testing.T) {
	rows := [][]string{{"current worktree", "/SBX/wt"}, {"age", "6y"}}
	styled := captureStdout(t, func() { printKeyValues(rows, 1, colorAlways, 0) })
	if !strings.Contains(styled, "\x1b[1;36m") {
		t.Errorf("title label is not a cyan title: %q", styled)
	}
	if !strings.Contains(styled, "\x1b[2m") {
		t.Errorf("value label is not faint: %q", styled)
	}
	if got, want := ansi.Strip(styled), "current worktree  /SBX/wt\nage               6y\n"; got != want {
		t.Errorf("stripped block = %q, want %q", got, want)
	}
}

// TestPrintKeyValuesFitsWidth pins the summary block's budget: a long value is
// elided to fit, the label survives, and no line exceeds the budget.
func TestPrintKeyValuesFaintsNonValues(t *testing.T) {
	rows := [][]string{
		{"current worktree", "/SBX/wt"},
		{"active time", "-"},
		{"cost", "unknown"},
		{"age", "6y"},
	}
	styled := captureStdout(t, func() { printKeyValues(rows, 1, colorAlways, 0) })
	// A non-value recedes with faint; a real value stays plain.
	for _, v := range []string{"-", "unknown"} {
		if !strings.Contains(styled, "\x1b[2m"+v) {
			t.Errorf("non-value %q is not faint: %q", v, styled)
		}
	}
	if strings.Contains(styled, "\x1b[2m6y") {
		t.Errorf("real value must stay plain: %q", styled)
	}
}

func TestPrintKeyValuesFitsWidth(t *testing.T) {
	rows := [][]string{
		{"current worktree", "/SBX/home/a/very/long/checkout/path/that/keeps/going/on"},
		{"cost", "$4.00"},
	}
	for _, width := range []int{80, 40, 30} {
		t.Run(fmt.Sprintf("%d", width), func(t *testing.T) {
			out := captureStdout(t, func() { printKeyValues(rows, 1, colorNever, width) })
			for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
				if w := dispWidth(line); w > width {
					t.Errorf("line exceeds %d cells: %d\n%q", width, w, line)
				}
			}
			if !strings.Contains(out, "current worktree") {
				t.Errorf("label lost at %d cols:\n%s", width, out)
			}
		})
	}
}

func assertWidths(t *testing.T, got, want []int) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("width count = %d, want %d", len(got), len(want))
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("width[%d] = %d, want %d", i, got[i], want[i])
		}
	}
}

func assertPinned(t *testing.T, headers []string, got, natural []int) {
	t.Helper()
	// STATUS is the only pinned status column (shrinkRank 0).
	for i, h := range headers {
		if h == "STATUS" && got[i] != natural[i] {
			t.Errorf("pinned column %s = %d, want %d", h, got[i], natural[i])
		}
	}
}

// assertNoSlivers keeps the historical helper contract shared with
// status_test.go: a kept column is at or above its header width or its declared
// floor, whichever is narrower. The strict policy (a kept column is whole or at
// its floor) is pinned by assertWholeOrDropped and the width_fix tests.
func assertNoSlivers(t *testing.T, headers []string, widths []int) {
	t.Helper()
	registry := columnRegistry()
	for i, w := range widths {
		if w == 0 {
			continue
		}
		floor := dispWidth(headers[i])
		if c, ok := registry[headers[i]]; ok && c.floor > 0 && c.floor < floor {
			floor = c.floor
		}
		if w < floor {
			t.Errorf("column %s = %d, narrower than its %d-cell floor", headers[i], w, floor)
		}
	}
}

// assertWholeOrDropped pins the unelidable contract: the named columns render
// their whole natural width or are dropped (width 0), never middle-elided.
func assertWholeOrDropped(t *testing.T, headers []string, got, natural []int, names ...string) {
	t.Helper()
	idx := headerIndex(headers)
	for _, h := range names {
		if got[idx[h]] != 0 && got[idx[h]] != natural[idx[h]] {
			t.Errorf("%s = %d, want whole %d or dropped", h, got[idx[h]], natural[idx[h]])
		}
	}
}

func assertWithin(t *testing.T, widths []int, budget int) {
	t.Helper()
	if got := lineWidth(widths); got > budget {
		t.Errorf("lineWidth = %d, exceeds budget %d", got, budget)
	}
}

// TestDropZeroColumns pins that zero-width columns are removed whole: the
// returned headers, rows and widths stay index-aligned, and the gutter
// disappears too.
func TestDropZeroColumns(t *testing.T) {
	headers := []string{"A", "B", "C", "D"}
	rows := [][]string{
		{"a1", "b1", "c1", "d1"},
		{"a2", "b2", "c2", "d2"},
	}
	widths := []int{10, 0, 5, 0}
	h, r, w := dropZeroColumns(headers, rows, widths, nil)
	if !slices.Equal(h, []string{"A", "C"}) {
		t.Errorf("headers = %v, want [A C]", h)
	}
	if !slices.Equal(r[0], []string{"a1", "c1"}) || !slices.Equal(r[1], []string{"a2", "c2"}) {
		t.Errorf("rows = %v", r)
	}
	if !slices.Equal(w, []int{10, 5}) {
		t.Errorf("widths = %v, want [10 5]", w)
	}
}

// TestDropZeroColumnsAllDropped pins that all-zero widths yield empty slices
// rather than nil slices, preserving the row structure.
func TestDropZeroColumnsAllDropped(t *testing.T) {
	headers := []string{"A", "B"}
	rows := [][]string{{"a1", "b1"}}
	widths := []int{0, 0}
	h, r, w := dropZeroColumns(headers, rows, widths, nil)
	if len(h) != 0 || len(r[0]) != 0 || len(w) != 0 {
		t.Errorf("all-dropped = %v / %v / %v, want empty", h, r, w)
	}
}

// TestDropZeroColumnsDisclosesHiddenColumns pins the disclosure contract: any
// dropped column is named on stderr (stdout stays machine-clean), so a missing
// column reads as hidden, not absent.
func TestDropZeroColumnsDisclosesHiddenColumns(t *testing.T) {
	header := strings.ToUpper(capabilities()[0].id)
	headers := []string{"PATH", header}
	rows := [][]string{{"/x", "yes"}}
	t.Run("capability warns", func(t *testing.T) {
		errOut := captureStderr(t, func() { dropZeroColumns(headers, rows, []int{10, 0}, nil) })
		if !strings.Contains(errOut, "terminal too narrow; hid "+header) {
			t.Fatalf("hidden capability must warn: %q", errOut)
		}
	})
	t.Run("core warns", func(t *testing.T) {
		errOut := captureStderr(t, func() { dropZeroColumns(headers, rows, []int{0, 5}, nil) })
		if !strings.Contains(errOut, "terminal too narrow; hid PATH") {
			t.Fatalf("hidden core column must warn: %q", errOut)
		}
	})
}

// TestStatusCellStyleNonValuesRecede pins that both price columns treat a
// non-value as a non-value: an absent or unpriced COST or LIST cell recedes
// instead of reading as a number.
func TestStatusCellStyleNonValuesRecede(t *testing.T) {
	render := statusCellRenderer(columnRegistry())
	for _, header := range []string{"COST", "LIST"} {
		for _, v := range []string{"-", "unknown"} {
			if got := render(header, v); !strings.Contains(got, "\x1b[2m") {
				t.Errorf("render(%s, %q) = %q, want faint ANSI", header, v, got)
			}
		}
		if got := render(header, "$1.00"); strings.Contains(got, "\x1b[2m") {
			t.Errorf("render(%s, \"$1.00\") = %q, want no faint ANSI", header, got)
		}
	}
}

// multiSelectFixtureCandidates seeds n candidates with long sandbox-like paths
// so the grid header fills the budget and the wrap-width contract is exercised.
func multiSelectFixtureCandidates(n int) []core.Worktree {
	base := time.Now().Add(-48 * time.Hour)
	// Synthetic portable sandbox root of comparable length to a real macOS
	// TMPDIR, so the wrap-width contract is exercised identically on every host.
	long := "sbx/" + strings.Repeat("sandbox/", 7) + "wt"
	out := make([]core.Worktree, n)
	for i := 1; i <= n; i++ {
		out[i-1] = core.Worktree{
			Path:     fmt.Sprintf("%s%d", long, i),
			Branch:   fmt.Sprintf("wt%d", i),
			LastUsed: base,
		}
	}
	return out
}

// renderMultiSelectAt renders the production picker field at cols.
func renderMultiSelectAt(cols int) string {
	f := gcPickerField(multiSelectFixtureCandidates(4), time.Now(), 0, false, cols)
	f.WithWidth(cols)
	return f.View()
}

// renderedCandidateRows counts the option rows in a rendered picker view: each
// candidate label (wtN) appears on exactly one line, so the line count equals
// the number of visible candidates.
func renderedCandidateRows(v string, n int) int {
	count := 0
	for _, line := range strings.Split(v, "\n") {
		for i := 1; i <= n; i++ {
			if strings.Contains(line, fmt.Sprintf("wt%d", i)) {
				count++
				break
			}
		}
	}
	return count
}
func hasExactID(v string, id int) bool {
	return slices.Contains(strings.FieldsFunc(v, func(r rune) bool { return r != '#' && (r < '0' || r > '9') }), fmt.Sprintf("#%d", id))
}

// renderedCandidateBullets counts the visible option rows in a rendered picker
// view by their bullet marker. Unlike renderedCandidateRows it works even when
// the grid drops the identifying columns at very narrow widths.
func renderedCandidateBullets(v string) int {
	count := 0
	for _, line := range strings.Split(v, "\n") {
		if strings.Contains(line, "•") || strings.Contains(line, "✓") {
			count++
		}
	}
	return count
}

// TestMultiSelectRendersEveryOption pins the candidate-visibility contract: the
// rendered field must show one option row per candidate at every width, the way
// the picker promises. The sweep covers the fencepost widths between the pinned
// cases so wrap parity drift cannot clip a trailing row unnoticed.
func TestMultiSelectRendersEveryOption(t *testing.T) {
	widths := []int{200, 80, 60, 55, 50, 44}
	for w := 61; w <= 199; w++ {
		widths = append(widths, w)
	}
	for _, cols := range widths {
		t.Run(fmt.Sprintf("%dcols", cols), func(t *testing.T) {
			v := renderMultiSelectAt(cols)
			if got := renderedCandidateRows(v, 4); got != 4 {
				t.Errorf("picker rendered %d/4 candidate rows at %d cols:\n%s", got, cols, v)
			}
		})
	}
}

// TestMultiSelectRendersEveryOptionNarrow pins the candidate-visibility contract
// below the pinned widths: every option row stays visible down to very narrow
// widths, even when the grid drops the identifying columns (which render as
// date-only rows).
func TestMultiSelectRendersEveryOptionNarrow(t *testing.T) {
	for _, cols := range []int{40, 35, 30} {
		t.Run(fmt.Sprintf("%dcols", cols), func(t *testing.T) {
			v := renderMultiSelectAt(cols)
			if got := renderedCandidateBullets(v); got != 4 {
				t.Errorf("picker rendered %d/4 option rows at %d cols:\n%s", got, cols, v)
			}
		})
	}
}

// TestMultiSelectResizeWhileFilteringKeepsEveryOption pins the resize-while-
// filter contract: a window-size shrink that lands while the filter is open
// must not leave the field clipped after the filter closes. The height/label
// rebuild is deferred to filter exit, so every candidate must still render.
func TestMultiSelectResizeWhileFilteringKeepsEveryOption(t *testing.T) {
	var sel []int
	f := gcPickerField(multiSelectFixtureCandidates(4), time.Now(), 0, false, 200)
	f.Value(&sel)
	form := huh.NewForm(huh.NewGroup(f)).WithShowHelp(false)

	m, _ := form.Update(tea.WindowSizeMsg{Width: 200, Height: 100})
	form = m.(*huh.Form)

	// Open the filter and type a matcher that keeps all four candidates.
	m, _ = form.Update(tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}))
	form = m.(*huh.Form)
	m, _ = form.Update(tea.KeyPressMsg(tea.Key{Text: "w", Code: 'w'}))
	form = m.(*huh.Form)

	// Shrink while the filter is open, then close it. The close adds the
	// /query chip line and requests a re-measure; simulate the follow-up
	// window size so the group viewport fits the field again.
	m, _ = form.Update(tea.WindowSizeMsg{Width: 60, Height: 100})
	form = m.(*huh.Form)
	m, _ = form.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEsc}))
	form = m.(*huh.Form)
	m, _ = form.Update(tea.WindowSizeMsg{Width: 60, Height: 100})
	form = m.(*huh.Form)

	v := form.View()
	if got := renderedCandidateRows(v, 4); got != 4 {
		t.Errorf("resized picker while filtering rendered %d/4 candidate rows:\n%s", got, v)
	}
}

// Short resize while filtering must not move huh's filter cursor (Home in
// restoreHover) away from the mirror: typed text appends, not prepends.
func TestMultiSelectShortResizeWhileFilteringKeepsCursor(t *testing.T) {
	form, sel := pickerFormAt200(t, multiSelectFixtureCandidates(4))
	upd := func(m tea.Msg) { mm, _ := form.Update(m); form = mm.(*huh.Form) }
	for _, r := range "/wt" {
		upd(tea.KeyPressMsg(tea.Key{Text: string(r), Code: r}))
	}
	upd(tea.WindowSizeMsg{Width: 60, Height: 8})
	upd(tea.KeyPressMsg(tea.Key{Text: "1", Code: '1'}))
	if v := ansi.Strip(form.View()); !strings.Contains(v, "/wt1") || strings.Contains(v, "/1wt") {
		t.Fatalf("filter after short resize lost cursor sync:\n%s", v)
	}
	upd(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	upd(tea.KeyPressMsg(tea.Key{Code: tea.KeySpace}))
	if !slices.Equal(*sel, []int{0}) {
		t.Errorf("Space after accepted /wt1 selected %v, want [0]", *sel)
	}
}

func TestMultiSelectEscTwiceAfterResizeWhileFiltering(t *testing.T) {
	form, sel := pickerFormAt200(t, multiSelectFixtureCandidates(4))
	upd := func(m tea.Msg) { mm, _ := form.Update(m); form = mm.(*huh.Form) }
	upd(tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}))
	for _, r := range "wt1" {
		upd(tea.KeyPressMsg(tea.Key{Text: string(r), Code: r}))
	}
	upd(tea.WindowSizeMsg{Width: 60, Height: 100})
	upd(tea.KeyPressMsg(tea.Key{Code: tea.KeyEsc}))
	found := slices.ContainsFunc(strings.Split(form.View(), "\n"), func(line string) bool { return strings.Contains(line, "wt1") && hasExactID(line, 0) })
	if !found {
		t.Fatalf("first Esc after resize did not render rebuilt wt1 #0 row:\n%s", form.View())
	}
	upd(tea.KeyPressMsg(tea.Key{Code: tea.KeyEsc})) // no follow-up WindowSizeMsg
	if v := form.View(); renderedCandidateRows(v, 4) != 4 {
		t.Fatalf("two Esc after resize rendered %d/4 wtN rows:\n%s", renderedCandidateRows(v, 4), v)
	}
	upd(tea.KeyPressMsg(tea.Key{Code: 'a', Mod: tea.ModCtrl}))
	if !slices.Equal(*sel, []int{0, 1, 2, 3}) {
		t.Errorf("ctrl+a after two Esc selected %v, want [0 1 2 3]", *sel)
	}
}

// TestMultiSelectResizeKeepsEveryOption pins the resize contract through the
// real form update path (huh/v2 form.go WindowSizeMsg → GroupWidth → WithWidth
// → WithHeight). Long shared-prefix paths make the label rebuild observable: a
// grid frozen at the old width renders every row truncated and identical, so
// the branch names must survive the 200→60 shrink.
func TestMultiSelectResizeKeepsEveryOption(t *testing.T) {
	var sel []int
	f := gcPickerField(multiSelectFixtureCandidates(4), time.Now(), 0, false, 200)
	f.Value(&sel)
	form := huh.NewForm(huh.NewGroup(f)).WithShowHelp(false)

	// First WindowSizeMsg at 200 cols, then a shrink to 60 cols; the form
	// re-applies the width on each message.
	m, _ := form.Update(tea.WindowSizeMsg{Width: 200, Height: 100})
	form = m.(*huh.Form)
	m, _ = form.Update(tea.WindowSizeMsg{Width: 60, Height: 100})
	form = m.(*huh.Form)

	v := form.View()
	if got := renderedCandidateRows(v, 4); got != 4 {
		t.Errorf("resized picker rendered %d/4 candidate rows:\n%s", got, v)
	}
}

// sendPickerKeys feeds key presses through the form's real update path.
func sendPickerKeys(form *huh.Form, keys ...tea.KeyPressMsg) *huh.Form {
	for _, k := range keys {
		m, _ := form.Update(k)
		form = m.(*huh.Form)
	}
	return form
}

// TestMultiSelectFilterSurvivesAcceptAndResize pins the filter-preservation
// contract: accepting a filter (Enter) must keep the filtered view (the /query
// chip lists the single filtered candidate, not all four), and ctrl+a must
// select only the filtered candidate.
func TestMultiSelectFilterSurvivesAcceptAndResize(t *testing.T) {
	// Accept keeps the filtered view: the list shows one bullet and ctrl+a
	// selects only the filtered candidate.
	t.Run("accept-keeps-filter", func(t *testing.T) {
		var sel []int
		f := gcPickerField(multiSelectFixtureCandidates(4), time.Now(), 0, false, 200)
		f.Value(&sel)
		form := huh.NewForm(huh.NewGroup(f)).WithShowHelp(false)
		m, _ := form.Update(tea.WindowSizeMsg{Width: 200, Height: 100})
		form = m.(*huh.Form)
		form = sendPickerKeys(form,
			tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}),
			tea.KeyPressMsg(tea.Key{Text: "w", Code: 'w'}),
			tea.KeyPressMsg(tea.Key{Text: "t", Code: 't'}),
			tea.KeyPressMsg(tea.Key{Text: "1", Code: '1'}),
			tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}),
		)
		// The close requested a re-measure (the chip adds a line); simulate the
		// follow-up window size so the group viewport fits the field again.
		m, _ = form.Update(tea.WindowSizeMsg{Width: 200, Height: 100})
		form = m.(*huh.Form)
		if got := renderedCandidateBullets(form.View()); got != 1 {
			t.Fatalf("accepted /wt1 rendered %d bullets, want 1:\n%s", got, form.View())
		}
		sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Code: 'a', Mod: tea.ModCtrl}))
		if !slices.Equal(sel, []int{0}) {
			t.Errorf("ctrl+a selected %v, want [0]", sel)
		}
	})

	// Accept then shrink: labels must rebuild at the new width under the
	// retained filter, and clearing the filter must restore one identifiable
	// row per candidate at that width.
	t.Run("accept-then-shrink-keeps-filter", func(t *testing.T) {
		var sel []int
		f := gcPickerField(multiSelectFixtureCandidates(4), time.Now(), 0, false, 200)
		f.Value(&sel)
		form := huh.NewForm(huh.NewGroup(f)).WithShowHelp(false)
		m, _ := form.Update(tea.WindowSizeMsg{Width: 200, Height: 100})
		form = m.(*huh.Form)
		form = sendPickerKeys(form,
			tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}),
			tea.KeyPressMsg(tea.Key{Text: "w", Code: 'w'}),
			tea.KeyPressMsg(tea.Key{Text: "t", Code: 't'}),
			tea.KeyPressMsg(tea.Key{Text: "1", Code: '1'}),
			tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}),
		)
		m, _ = form.Update(tea.WindowSizeMsg{Width: 200, Height: 100})
		form = m.(*huh.Form)
		m, _ = form.Update(tea.WindowSizeMsg{Width: 60, Height: 100})
		form = m.(*huh.Form)
		v := form.View()
		if got := renderedCandidateBullets(v); got != 1 || !strings.Contains(v, "wt1") {
			t.Fatalf("accepted filter after shrink rendered %d bullets (wt1 visible: %v), want 1 with branch:\n%s", got, strings.Contains(v, "wt1"), v)
		}
		sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Code: 'a', Mod: tea.ModCtrl}))
		if !slices.Equal(sel, []int{0}) {
			t.Errorf("ctrl+a after shrink selected %v, want [0]", sel)
		}
		form = sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Code: tea.KeyEsc}))
		v = form.View()
		for i := 1; i <= 4; i++ {
			if !strings.Contains(v, fmt.Sprintf("wt%d", i)) {
				t.Errorf("clearing filter after shrink lost branch row wt%d:\n%s", i, v)
			}
		}
	})
}

// TestMultiSelectNarrowResizeSelectsOnlyHighlighted pins the always-ID
// contract: at narrow widths (down to 7 cols, PATH/BRANCH dropped) each row
// shows its #index, and one Space press toggles only the highlighted candidate.
func TestMultiSelectNarrowResizeSelectsOnlyHighlighted(t *testing.T) {
	var sel []int
	cands := multiSelectFixtureCandidates(12)
	now := time.Now()
	for i := range cands { // identical incl. date: only #index distinguishes rows
		cands[i].Path, cands[i].Branch, cands[i].LastUsed = cands[0].Path, cands[0].Branch, cands[0].LastUsed
	}
	f := gcPickerField(cands, now, 0, false, 200)
	f.Value(&sel)
	form := huh.NewForm(huh.NewGroup(f)).WithShowHelp(false)
	m, _ := form.Update(tea.WindowSizeMsg{Width: 200, Height: 100})
	form = m.(*huh.Form)
	m, _ = form.Update(tea.WindowSizeMsg{Width: 40, Height: 100})
	form = m.(*huh.Form)
	v := form.View()
	for i := range cands {
		if !hasExactID(v, i) {
			t.Errorf("row %d at 40 cols misses #%d:\n%s", i, i, v)
		}
	}
	m, _ = form.Update(tea.WindowSizeMsg{Width: 35, Height: 100})
	form = m.(*huh.Form)
	if got := renderedCandidateBullets(form.View()); got != 12 {
		t.Errorf("35 cols misses rows (%d/12 bullets):\n%s", got, form.View())
	}
	sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Code: tea.KeySpace}))
	if !slices.Equal(sel, []int{0}) {
		t.Errorf("Space at 35 cols selected %v, want [0]", sel)
	}
	for _, w := range []int{7, 8, 9} { // budget floors at 1, never 0 (unbounded grid clips #index away)
		m, _ = form.Update(tea.WindowSizeMsg{Width: w, Height: 100})
		form = m.(*huh.Form)
		for i := range cands {
			if v := form.View(); !hasExactID(v, i) {
				t.Errorf("%d cols misses #%d:\n%s", w, i, v)
			}
		}
	}
	sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Code: tea.KeySpace})) // toggles only #0 back off
	if len(sel) != 0 {
		t.Errorf("Space at 9 cols left %v, want [] (only #0 toggled)", sel)
	}
}

// TestMultiSelectPastedFilterAccept pins the paste contract: a bracketed
// paste into the filter must survive acceptance, so ctrl+a selects only the
// matching candidates.
func TestMultiSelectPastedFilterAccept(t *testing.T) {
	var sel []int
	f := gcPickerField(multiSelectFixtureCandidates(4), time.Now(), 0, false, 200)
	f.Value(&sel)
	form := huh.NewForm(huh.NewGroup(f)).WithShowHelp(false)
	m, _ := form.Update(tea.WindowSizeMsg{Width: 200, Height: 100})
	form = m.(*huh.Form)
	form = sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}))
	m, _ = form.Update(tea.PasteMsg{Content: "wt1"})
	form = m.(*huh.Form)
	form = sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	m, _ = form.Update(tea.WindowSizeMsg{Width: 200, Height: 100})
	form = m.(*huh.Form)
	if got := renderedCandidateBullets(form.View()); got != 1 {
		t.Fatalf("accepted pasted /wt1 rendered %d bullets, want 1:\n%s", got, form.View())
	}
	sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Code: 'a', Mod: tea.ModCtrl}))
	if !slices.Equal(sel, []int{0}) {
		t.Errorf("ctrl+a after pasted filter selected %v, want [0]", sel)
	}
}

// TestMultiSelectPastedUnmatchedAccept pins unmatched-pasted-filter acceptance: the /zzz chip must clear and rows must stay visible.
func TestMultiSelectPastedUnmatchedAccept(t *testing.T) {
	for _, tc := range []struct {
		name      string
		w, h, min int
	}{{"200x100", 200, 100, 4}, {"60x6", 60, 6, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			form, _ := pickerFormAt200(t, multiSelectFixtureCandidates(4))
			upd := func(msg tea.Msg) { m, _ := form.Update(msg); form = m.(*huh.Form) }
			if tc.w != 200 {
				upd(tea.WindowSizeMsg{Width: tc.w, Height: tc.h})
			}
			upd(tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}))
			upd(tea.PasteMsg{Content: "zzz"})
			upd(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
			upd(tea.WindowSizeMsg{Width: tc.w, Height: tc.h})
			v := form.View()
			if strings.Contains(v, "/zzz") {
				t.Errorf("unmatched pasted chip retained:\n%s", v)
			}
			if got := renderedCandidateBullets(v); got < tc.min {
				t.Errorf("%s rendered %d bullets, want >=%d:\n%s", tc.name, got, tc.min, v)
			}
		})
	}
}

// TestMultiSelectPasteAtMovedCursor: from non-matching /w1, paste 't' between
// w and 1 yields /wt1; accepting it keeps 1 bullet, Space selects [0], one
// Enter completes, Esc clears the chip, and a new filter starts clean.
func TestMultiSelectPasteAtMovedCursor(t *testing.T) {
	setup := func() (*huh.Form, *[]int) {
		var sel []int
		f := gcPickerField(multiSelectFixtureCandidates(4), time.Now(), 0, false, 200)
		f.Value(&sel)
		form := huh.NewForm(huh.NewGroup(f)).WithShowHelp(false)
		m, _ := form.Update(tea.WindowSizeMsg{Width: 200, Height: 100})
		form = m.(*huh.Form)
		for _, r := range "/w1" {
			form = sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Text: string(r), Code: r}))
		}
		form = sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Code: tea.KeyLeft}))
		m, _ = form.Update(tea.PasteMsg{Content: "t"})
		form = sendPickerKeys(m.(*huh.Form), tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
		if got := renderedCandidateBullets(form.View()); got != 1 {
			t.Fatalf("accepted pasted-at-cursor /wt1 rendered %d bullets, want 1:\n%s", got, form.View())
		}
		return form, &sel
	}
	form, sel := setup()
	form = sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Code: tea.KeySpace}))
	if !slices.Equal(*sel, []int{0}) {
		t.Errorf("Space after pasted-at-cursor filter selected %v, want [0]", *sel)
	}
	m, cmd := form.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	form = m.(*huh.Form)
	var queue []tea.Msg
	if cmd != nil {
		queue = drainCmd(cmd)
	}
	for len(queue) > 0 {
		var c tea.Cmd
		m, c = form.Update(queue[0])
		form, queue = m.(*huh.Form), queue[1:]
		if c != nil {
			queue = append(queue, drainCmd(c)...)
		}
	}
	if form.State != huh.StateCompleted {
		t.Errorf("single Enter after accept left state %v, want StateCompleted", form.State)
	}
	form, _ = setup()
	form = sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Code: tea.KeyEsc}))
	if v := form.View(); renderedCandidateBullets(v) != 4 { // chip text-cleared proven by the clean /wt filter below ("/wt1" also occurs in paths)
		t.Errorf("Esc after accept kept chip/rows:\n%s", v)
	}
	form = sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}), tea.KeyPressMsg(tea.Key{Text: "w", Code: 'w'}), tea.KeyPressMsg(tea.Key{Text: "t", Code: 't'}))
	if v := form.View(); strings.Contains(v, "/wtwt1") || !strings.Contains(v, "/wt") {
		t.Errorf("new filter after Esc rendered:\n%s", v)
	}
}

// pickerFormAt200 builds a real Form at 200 cols bound to sel.
func pickerFormAt200(t *testing.T, cands []core.Worktree) (*huh.Form, *[]int) {
	t.Helper()
	var sel []int
	f := gcPickerField(cands, time.Now(), 0, false, 200)
	f.Value(&sel)
	form := huh.NewForm(huh.NewGroup(f)).WithShowHelp(false)
	m, _ := form.Update(tea.WindowSizeMsg{Width: 200, Height: 100})
	return m.(*huh.Form), &sel
}

// TestMultiSelectPathFilterResizeNoPanic pins the empty-result contract: a
// filter that matched at the old width but matches nothing at the new width
// must not leave an empty option list behind.
func TestMultiSelectPathFilterResizeNoPanic(t *testing.T) {
	var sel []int
	f := gcPickerField(multiSelectFixtureCandidates(4), time.Now(), 0, false, 200)
	f.Value(&sel)
	form := huh.NewForm(huh.NewGroup(f)).WithShowHelp(false)
	m, _ := form.Update(tea.WindowSizeMsg{Width: 200, Height: 100})
	form = m.(*huh.Form)
	form = sendPickerKeys(form,
		tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}),
		tea.KeyPressMsg(tea.Key{Text: "s", Code: 's'}),
		tea.KeyPressMsg(tea.Key{Text: "b", Code: 'b'}),
		tea.KeyPressMsg(tea.Key{Text: "x", Code: 'x'}),
		tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}),
	)
	m, _ = form.Update(tea.WindowSizeMsg{Width: 60, Height: 100})
	form = m.(*huh.Form)
	form = sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if got := renderedCandidateBullets(form.View()); got != 4 {
		t.Fatalf("unmatched-after-shrink filter rendered %d bullets, want 4:\n%s", got, form.View())
	}
	sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Code: tea.KeySpace}))
	if !slices.Equal(sel, []int{0}) {
		t.Errorf("Space after unmatched filter selected %v, want [0]", sel)
	}
}

func TestMultiSelectRebuildKeepsHighlight(t *testing.T) { // Esc-clear/resize keep #1 ([0 1]); End+resize keeps last (#3, or #11 under retained /wt1), so Space toggles exactly the highlighted candidate.
	base := []tea.KeyPressMsg{{Code: tea.KeySpace}, {Text: "/", Code: '/'}, {Text: "w", Code: 'w'}, {Text: "t", Code: 't'}, {Code: tea.KeyEnter}, {Code: tea.KeyDown}}
	for _, tr := range []struct {
		name string
		msg  tea.Msg
		n    int
		prep []tea.KeyPressMsg
		want []int
	}{{"esc-clear", tea.KeyPressMsg(tea.Key{Code: tea.KeyEsc}), 4, base, []int{0, 1}}, {"resize-60", tea.WindowSizeMsg{Width: 60, Height: 100}, 4, base, []int{0, 1}}, {"end-resize-60", tea.WindowSizeMsg{Width: 60, Height: 100}, 4, []tea.KeyPressMsg{{Code: tea.KeyEnd}}, []int{3}}, {"end-resize-retained-filter", tea.WindowSizeMsg{Width: 60, Height: 100}, 12, []tea.KeyPressMsg{{Text: "/", Code: '/'}, {Text: "w", Code: 'w'}, {Text: "t", Code: 't'}, {Text: "1", Code: '1'}, {Code: tea.KeyEnter}, {Code: tea.KeyEnd}}, []int{11}}} {
		t.Run(tr.name, func(t *testing.T) {
			form, sel := pickerFormAt200(t, multiSelectFixtureCandidates(tr.n))
			form = sendPickerKeys(form, tr.prep...)
			m, _ := form.Update(tr.msg)
			form = sendPickerKeys(m.(*huh.Form), tea.KeyPressMsg{Code: tea.KeySpace})
			if !slices.Equal(*sel, tr.want) {
				t.Errorf("Space selected %v, want %v:\n%s", *sel, tr.want, form.View())
			}
		})
	}
}

func TestMultiSelectClearUnmatchedFilterAfterResizeKeepsCursor(t *testing.T) { // /wt2 hovered #1 unmatched at 35 cols: clear must keep cursor on #1.
	form, sel := pickerFormAt200(t, multiSelectFixtureCandidates(4))
	upd := func(m tea.Msg) { mm, _ := form.Update(m); form = mm.(*huh.Form) }
	form = sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}), tea.KeyPressMsg(tea.Key{Text: "w", Code: 'w'}), tea.KeyPressMsg(tea.Key{Text: "t", Code: 't'}), tea.KeyPressMsg(tea.Key{Text: "2", Code: '2'}), tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	upd(tea.WindowSizeMsg{Width: 35, Height: 100})
	upd(tea.KeyPressMsg(tea.Key{Code: tea.KeySpace}))
	if !slices.Equal(*sel, []int{1}) {
		t.Errorf("Space selected %v, want [1]", *sel)
	}
}

func TestMultiSelectPartialFilterAfterResizeKeepsRemaining(t *testing.T) { // /needle: #0 PATH-only, #1 BRANCH at 200; at 60 PATH hidden, retained filter must keep [#1].
	c := multiSelectFixtureCandidates(4)
	c[0].Path += "/needle"
	c[1].Branch = "needle1"
	form, sel := pickerFormAt200(t, c)
	upd := func(m tea.Msg) { mm, _ := form.Update(m); form = mm.(*huh.Form) }
	upd(tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}))
	upd(tea.PasteMsg{Content: "needle"})
	upd(tea.KeyPressMsg{Code: tea.KeyEnter})
	upd(tea.WindowSizeMsg{Width: 60, Height: 100})
	upd(tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl})
	if got := renderedCandidateBullets(form.View()); got != 1 || !slices.Equal(*sel, []int{1}) {
		t.Errorf("partial resize: bullets=%d sel=%v, want 1/[1]:\n%s", got, *sel, form.View())
	}
}

// TestMultiSelectHeightResizeRestoresRows pins the height-only resize
// contract: growing the terminal at unchanged width must restore rows that
// huh capped while the terminal was short.
func TestMultiSelectHeightResizeRestoresRows(t *testing.T) {
	var sel []int
	f := gcPickerField(multiSelectFixtureCandidates(4), time.Now(), 0, false, 80)
	f.Value(&sel)
	form := huh.NewForm(huh.NewGroup(f)).WithShowHelp(false)
	m, _ := form.Update(tea.WindowSizeMsg{Width: 80, Height: 5})
	form = m.(*huh.Form)
	m, _ = form.Update(tea.WindowSizeMsg{Width: 80, Height: 100})
	form = m.(*huh.Form)
	if got := renderedCandidateRows(form.View(), 4); got != 4 {
		t.Errorf("height-only growth rendered %d/4 candidate rows:\n%s", got, form.View())
	}
}

// TestMultiSelectFilterExitKeepsHeightCap pins the short-terminal cap: at
// 80x7 huh caps the field; after a filter-exit rebuild, batched Down/Space
// keys (no follow-up WindowSizeMsg) must only reach rows in the capped view.
func TestMultiSelectFilterExitKeepsHeightCap(t *testing.T) {
	run := func(query string, clear bool) {
		var sel []int
		f := gcPickerField(multiSelectFixtureCandidates(12), time.Now(), 0, false, 80)
		f.Value(&sel)
		form := huh.NewForm(huh.NewGroup(f)).WithShowHelp(false)
		m, _ := form.Update(tea.WindowSizeMsg{Width: 80, Height: 7})
		form = m.(*huh.Form)
		// Batched keys: no WindowSizeMsg after filter exit; safety must not
		// depend on the async RequestWindowSize re-measure landing first.
		exit := func(k tea.KeyPressMsg) { form = sendPickerKeys(form, k) }
		for i := 0; i < 11; i++ {
			form = sendPickerKeys(form, tea.KeyPressMsg{Code: tea.KeyDown})
		}
		if !hasExactID(form.View(), 11) {
			t.Fatalf("/%s: 11 Downs pre-filter did not reach visible #11:\n%s", query, form.View())
		}
		for _, r := range "/" + query {
			form = sendPickerKeys(form, tea.KeyPressMsg{Text: string(r), Code: r})
		}
		exit(tea.KeyPressMsg{Code: tea.KeyEnter})
		if clear {
			exit(tea.KeyPressMsg{Code: tea.KeyEsc})
		}
		for i := 0; i < 11; i++ {
			form = sendPickerKeys(form, tea.KeyPressMsg{Code: tea.KeyDown})
		}
		view := form.View() // immediately before Space; no WindowSizeMsg since exit
		hl := ""
		for _, l := range strings.Split(view, "\n") {
			if strings.Contains(l, ">") {
				hl = l
			}
		}
		if !hasExactID(hl, 11) {
			t.Fatalf("/%s: highlighted row %q is not visible #11:\n%s", query, hl, view)
		}
		form = sendPickerKeys(form, tea.KeyPressMsg{Code: tea.KeySpace})
		if !slices.Equal(sel, []int{11}) {
			t.Errorf("/%s: Space selected %v, want visible [11]", query, sel)
		}
	}
	run("wt1", true)
	run("zzz", false)
}

// TestMultiSelectQueryChipDoesNotClipAtNarrowWidth pins the chip-height
// contract: closing a filter (Enter or Esc; both retain the query) leaves the
// /query chip line on screen, and the height must include it or the last
// candidate gets clipped at narrow widths.
func TestMultiSelectQueryChipDoesNotClipAtNarrowWidth(t *testing.T) {
	for _, close := range []struct {
		name string
		key  tea.Key
	}{
		{"enter", tea.Key{Code: tea.KeyEnter}},
		{"esc", tea.Key{Code: tea.KeyEsc}},
	} {
		t.Run("60cols-close-"+close.name, func(t *testing.T) {
			var sel []int
			f := gcPickerField(multiSelectFixtureCandidates(4), time.Now(), 0, false, 60)
			f.Value(&sel)
			form := huh.NewForm(huh.NewGroup(f)).WithShowHelp(false)
			m, _ := form.Update(tea.WindowSizeMsg{Width: 60, Height: 100})
			form = m.(*huh.Form)
			form = sendPickerKeys(form,
				tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}),
				tea.KeyPressMsg(tea.Key{Text: "w", Code: 'w'}),
			)
			form = sendPickerKeys(form, tea.KeyPressMsg(close.key))
			// The close requested a re-measure (the chip adds a line); simulate the
			// follow-up window size so the group viewport fits the field again.
			m, _ = form.Update(tea.WindowSizeMsg{Width: 60, Height: 100})
			form = m.(*huh.Form)
			if got := renderedCandidateBullets(form.View()); got != 4 {
				t.Errorf("closing the filter rendered %d/4 bullets, want 4 (chip line must not clip a candidate):\n%s", got, form.View())
			}
		})
	}
}

// BenchmarkReviewStatusCell tracks per-cell allocations in the status style
// path: the registry lookup must be built once per render, not per cell.
func BenchmarkReviewStatusCell(b *testing.B) {
	render := statusCellRenderer(columnRegistry())
	headers := []string{"PATH", "BRANCH", "UPSTREAM", "LAST USED", "AGE", "ACTIVE", "COST", "LIST", "STATUS", "TEMP", "INTEGRATIONS"}
	row := []string{"/SBX/wt", "main", "-", "2026-10-24", "10d 3h", "~2M 16d", "$101.19", "$1,738.95", "ACTIVE", "-", "chunk mcp pi claude"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		for j, h := range headers {
			render(h, row[j])
		}
	}
}
func TestMultiSelectAltEscEnterKeepAcceptedFilter(t *testing.T) { // huh matches plain esc/enter only: Alt+Esc after accept must not clear, Alt+Enter while filtering must not accept/setFilterEmpty; plain keys still work.
	esc := func(mod tea.KeyMod) tea.KeyPressMsg { return tea.KeyPressMsg(tea.Key{Code: tea.KeyEsc, Mod: mod}) }
	enter := func(mod tea.KeyMod) tea.KeyPressMsg { return tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter, Mod: mod}) }
	form, sel := pickerFormAt200(t, multiSelectFixtureCandidates(4))
	form = sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}))
	m, _ := form.Update(tea.PasteMsg{Content: "wt1"})
	form = sendPickerKeys(m.(*huh.Form), enter(tea.ModAlt), enter(0), esc(tea.ModAlt), tea.KeyPressMsg(tea.Key{Code: 'a', Mod: tea.ModCtrl}))
	if !slices.Equal(*sel, []int{0}) {
		t.Errorf("Alt+Enter/Alt+Esc + Ctrl+A selected %v, want [0]", *sel)
	}
	form = sendPickerKeys(form, esc(0))
	if got := renderedCandidateBullets(form.View()); got != 4 {
		t.Errorf("plain Esc rendered %d bullets, want 4 (clear):\n%s", got, form.View())
	}
}
func TestMultiSelectFilteredHiddenAfterResize(t *testing.T) { // f1: accepted /wt1 + End->#11 at 200; shrinking to 60x8 must keep highlighted #11 rendered so immediate Space=[11]; 60x5 renders 0 rows so Space is a no-op.
	setup := func(h int) (*huh.Form, *[]int) {
		form, sel := pickerFormAt200(t, multiSelectFixtureCandidates(12))
		upd := func(m tea.Msg) { mm, _ := form.Update(m); form = mm.(*huh.Form) }
		for _, r := range "/wt1" {
			upd(tea.KeyPressMsg(tea.Key{Text: string(r), Code: r}))
		}
		form = sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}), tea.KeyPressMsg(tea.Key{Code: tea.KeyEnd}))
		upd(tea.WindowSizeMsg{Width: 60, Height: h})
		return form, sel
	}
	form, sel := setup(8)
	if !slices.ContainsFunc(strings.Split(form.View(), "\n"), func(l string) bool { return strings.Contains(l, ">") && hasExactID(l, 11) }) {
		t.Fatalf("highlighted #11 row hidden after resize to 60x8:\n%s", form.View())
	}
	sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Code: tea.KeySpace}))
	if !slices.Equal(*sel, []int{11}) {
		t.Errorf("Space after resize selected %v, want [11]", *sel)
	}
	form, sel = setup(5)
	if got := renderedCandidateBullets(form.View()); got != 0 {
		t.Fatalf("60x5 rendered %d rows, want 0:\n%s", got, form.View())
	}
	sendPickerKeys(form, tea.KeyPressMsg(tea.Key{Code: tea.KeySpace}))
	if len(*sel) != 0 {
		t.Errorf("Space with zero visible rows selected %v, want []", *sel)
	}
}

func TestPickerEmptyFilterNavNoPanic(t *testing.T) { // rows in order: typed/pasted unmatched "zzz" + Ctrl+D, exit Enter/Esc (4 evidence sequences), then typed Down+Enter control; each ends Space+200x100 resize.
	for i, seq := range [][]tea.Msg{
		{tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}), tea.KeyPressMsg(tea.Key{Text: "z", Code: 'z'}), tea.KeyPressMsg(tea.Key{Text: "z", Code: 'z'}), tea.KeyPressMsg(tea.Key{Text: "z", Code: 'z'}), tea.KeyPressMsg(tea.Key{Code: 'd', Mod: tea.ModCtrl}), tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}), tea.KeyPressMsg(tea.Key{Code: tea.KeySpace}), tea.WindowSizeMsg{Width: 200, Height: 100}},
		{tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}), tea.KeyPressMsg(tea.Key{Text: "z", Code: 'z'}), tea.KeyPressMsg(tea.Key{Text: "z", Code: 'z'}), tea.KeyPressMsg(tea.Key{Text: "z", Code: 'z'}), tea.KeyPressMsg(tea.Key{Code: 'd', Mod: tea.ModCtrl}), tea.KeyPressMsg(tea.Key{Code: tea.KeyEsc}), tea.KeyPressMsg(tea.Key{Code: tea.KeySpace}), tea.WindowSizeMsg{Width: 200, Height: 100}},
		{tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}), tea.PasteMsg{Content: "zzz"}, tea.KeyPressMsg(tea.Key{Code: 'd', Mod: tea.ModCtrl}), tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}), tea.KeyPressMsg(tea.Key{Code: tea.KeySpace}), tea.WindowSizeMsg{Width: 200, Height: 100}},
		{tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}), tea.PasteMsg{Content: "zzz"}, tea.KeyPressMsg(tea.Key{Code: 'd', Mod: tea.ModCtrl}), tea.KeyPressMsg(tea.Key{Code: tea.KeyEsc}), tea.KeyPressMsg(tea.Key{Code: tea.KeySpace}), tea.WindowSizeMsg{Width: 200, Height: 100}},
		{tea.KeyPressMsg(tea.Key{Text: "/", Code: '/'}), tea.KeyPressMsg(tea.Key{Text: "z", Code: 'z'}), tea.KeyPressMsg(tea.Key{Text: "z", Code: 'z'}), tea.KeyPressMsg(tea.Key{Text: "z", Code: 'z'}), tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}), tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}), tea.KeyPressMsg(tea.Key{Code: tea.KeySpace}), tea.WindowSizeMsg{Width: 200, Height: 100}},
	} {
		form, sel := pickerFormAt200(t, multiSelectFixtureCandidates(4))
		upd := func(msg tea.Msg) { m, _ := form.Update(msg); form = m.(*huh.Form) }
		for _, msg := range seq {
			upd(msg)
		}
		if got := renderedCandidateBullets(form.View()); got != 4 || !slices.Equal(*sel, []int{0}) {
			t.Fatalf("row %d: recovered %d/4 bullets, Space selected %v, want 4/[0]:\n%s", i, got, *sel, form.View())
		}
	}
}
