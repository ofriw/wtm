package main

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"wtm/internal/core"
	"wtm/internal/harness"
	"wtm/internal/usage"

	"charm.land/lipgloss/v2"
)

// status_table.go — the status table: the column registry and cell grammar,
// the width fit, and the legends that explain the cost marks.

// columnContext carries the volatile inputs a cell may need, so cell funcs
// stay pure and the registry stays the single source of truth. active is the
// project's applicable capabilities, so the grouped cell and the wide columns
// agree on what to show and what to mark n/a. gridRows fills it, so no caller
// can build a grid whose cells disagree about applicability.
type columnContext struct {
	now    time.Time
	ttl    time.Duration
	active []harness.Capability
}

// colStyle is the semantic style key of a fixed column. The UI maps the key to
// a style, so styling keys off the registry instead of header string literals.
type colStyle int

const (
	stylePlain     colStyle = iota // identity/measurement cells
	styleStatus                    // the STATUS word
	styleTemp                      // the TEMP countdown
	styleUpstream                  // UPSTREAM presence
	styleSecondary                 // COST/LIST non-values
	styleStale                     // BRANCH/LAST USED stale markers
)

// worktreeColumn is one grid column: its header, its projection from a
// worktree, its style key, and its fit policy. shrinkRank is the fit order (0
// = pinned): a lower rank gives up width or drops whole first. floor is the
// hard minimum width of a shrinkable column; the fit never shrinks below it.
// floor 0 means the column has no useful minimum, so it drops whole. This
// registry is the single source of truth for the status table and the gc
// picker, so the two can never drift apart.
type worktreeColumn struct {
	header     string
	cell       func(core.Worktree, columnContext) string
	style      colStyle
	rightAlign bool
	shrinkRank int
	floor      int
	// unelidable columns must not be middle-elided: a cut measurement hides its
	// magnitude, which reads as a wrong value. A floor-0 unelidable column drops
	// whole in the shrink pass; a column with a floor keeps its natural width and
	// drops whole only in the overflow pass (with the stderr disclosure).
	unelidable bool
}

// cell funcs wrap the display formatters so the registry stays declarative.
func cellPath(w core.Worktree, _ columnContext) string     { return core.DisplayPath(w.Path) }
func cellBranch(w core.Worktree, _ columnContext) string   { return w.BranchName() }
func cellUpstream(w core.Worktree, _ columnContext) string { return upstreamCell(w) }
func cellLastUsed(w core.Worktree, _ columnContext) string { return lastUsedCell(w) }
func cellStatus(w core.Worktree, c columnContext) string   { return w.Status(c.now, c.ttl) }

func lastUsedCell(w core.Worktree) string {
	if w.LastUsed.IsZero() {
		return neverValue
	}
	return w.LastUsed.Format("2006-01-02")
}

// upstreamCell is the status display for a branch's upstream; "-" when the
// branch has none, so whether gc will delete a remote branch is obvious.
func upstreamCell(w core.Worktree) string {
	if !w.Upstream.Present() {
		return usage.DashValue
	}
	return w.Upstream.Short
}

// dirtyCell is the gc picker's uncommitted-change signal. "-" keeps the column
// scannable and mirrors the inventory columns' neutral value.
func dirtyCell(w core.Worktree) string {
	if w.Dirty {
		return "dirty"
	}
	return usage.DashValue
}

// cellAge is the wall-clock life of the worktree; "-" when the creation mark
// is absent, including one after the report instant (worktreeCreated treats a
// future stamp as no mark), so an unknown age never reads as a real zero.
func cellAge(w core.Worktree, c columnContext) string {
	if w.Created.IsZero() {
		return usage.DashValue
	}
	return usage.HumanDuration(c.now.Sub(w.Created))
}

// partialValue prefixes the shared "not exact" marker. A partial total must not
// render a lost-data value as exact; zero-with-loss stays unknown below.
func partialValue(s string, partial bool) string {
	if partial {
		return usage.MarkNotExact(s)
	}
	return s
}

// activeCellValue owns the ACTIVE cell grammar and reports whether the value
// carries the partial marker. A partial total reads "unknown" when it has no
// readable events, or no readable span, and "~<duration>" when it has some.
// The legend reads the flag, so it never explains a marker that cannot render.
func activeCellValue(w core.Worktree) (string, bool) {
	if w.Usage == nil {
		return usage.DashValue, false
	}
	if w.Usage.Partial {
		active := w.Usage.Active()
		if !w.Usage.HasEvents() || active == 0 {
			return usage.UnknownValue, false
		}
		return partialValue(usage.HumanDuration(active), true), true
	}
	return usage.HumanDuration(w.Usage.Active()), false
}

// cellActive is the union of the worktree's causal turns; "-" only when the
// worktree has no events. A worktree with point events has a zero span, which
// reads as "0s": measured-but-empty usage must not hide behind "-".
func cellActive(w core.Worktree, _ columnContext) string {
	s, _ := activeCellValue(w)
	return s
}

// cellCost is the billed amount: what the credentials actually charge. "-" when
// there are no events and "unknown" when any contributor is unpriced. A proven
// subscription's pay-as-you-go price renders beside it in its own LIST column,
// so one header always labels one right-aligned number.
func cellCost(w core.Worktree, _ columnContext) string {
	if w.Usage == nil {
		return usage.DashValue
	}
	return usage.MoneyCell(w.Usage.Cost().Billed)
}

// cellList is the LIST cell for one worktree: the pay-as-you-go price of the
// same tokens, "-" unless a proven subscription made it differ.
func cellList(w core.Worktree, _ columnContext) string { return listCell(w.Cost()) }

// listCell renders a pair's list side. One rule serves the worktree cell and
// the model cell, so both recede to "-" on the same condition.
func listCell(p core.CostPair) string {
	if !usage.PairShowsList(p) {
		return usage.DashValue
	}
	return usage.MoneyCell(p.List)
}

// cellTemp shows the remaining idle window, or a dash for permanent checkouts.
func cellTemp(w core.Worktree, c columnContext) string {
	if !w.Temp {
		return usage.DashValue
	}
	return remainingWindowLabel(w.TempExpiresAt(), c.now)
}

// cellIntegrations lists the integrations the worktree actually has: the token
// per present capability, token~ per partial. Absent capabilities are omitted,
// so the cell claims only what is there; "-" when there is nothing to claim.
func cellIntegrations(w core.Worktree, c columnContext) string {
	var tokens []string
	for _, capItem := range c.active {
		if s := w.Caps[capItem.ID()]; s != core.CapAbsent {
			tokens = append(tokens, capItem.GroupedToken(s))
		}
	}
	if len(tokens) == 0 {
		return usage.DashValue
	}
	return strings.Join(tokens, " ")
}

func cellUncommitted(w core.Worktree, _ columnContext) string { return dirtyCell(w) }

var (
	// Fit order: a lower rank is sacrificed first. Zero-floor columns
	// (capabilities, the token group, MODEL) drop whole in the shrink pass;
	// elidable columns shrink toward their floor; unelidable columns keep natural
	// width. When the floors still overflow, dropOverflowColumns drops whole
	// columns in the same rank order: LIST, then INTEGRATIONS, then identity, then
	// the measurements. Measurement columns are unelidable: they render their
	// whole value or drop whole, never a truncated number that reads as a
	// different value.
	colPath     = worktreeColumn{header: "PATH", cell: cellPath, shrinkRank: 3, floor: 12}
	colBranch   = worktreeColumn{header: "BRANCH", cell: cellBranch, style: styleStale, shrinkRank: 5, floor: 8}
	colUpstream = worktreeColumn{header: "UPSTREAM", cell: cellUpstream, style: styleUpstream, shrinkRank: 4, floor: 8}
	colLastUsed = worktreeColumn{header: "LAST USED", cell: cellLastUsed, style: styleStale, rightAlign: true, shrinkRank: 6, floor: 10, unelidable: true}
	colAge      = worktreeColumn{header: "AGE", cell: cellAge, rightAlign: true, shrinkRank: 7, floor: 3, unelidable: true}
	colActive   = worktreeColumn{header: "ACTIVE", cell: cellActive, rightAlign: true, shrinkRank: 8, floor: 6, unelidable: true}
	colCost     = worktreeColumn{header: "COST", cell: cellCost, style: styleSecondary, rightAlign: true, shrinkRank: 9, floor: 4, unelidable: true}
	// colList is the data-dependent pay-as-you-go column beside COST (see
	// withListColumn). It drops whole and it drops first: a counterfactual price
	// is the most dispensable number here, and a price must never middle-cut.
	colList   = worktreeColumn{header: "LIST", cell: cellList, style: styleSecondary, rightAlign: true, shrinkRank: 1, unelidable: true}
	colStatus = worktreeColumn{header: "STATUS", cell: cellStatus, style: styleStatus}
	// colTemp is pinned (rank 0): the reclaim countdown is never elided. Only the
	// tail-first last resort drops it, when the budget cannot hold the pinned set.
	colTemp         = worktreeColumn{header: "TEMP", cell: cellTemp, style: styleTemp}
	colIntegrations = worktreeColumn{header: "INTEGRATIONS", cell: cellIntegrations, shrinkRank: 2, floor: 6, unelidable: true}
	colUncommitted  = worktreeColumn{header: "UNCOMMITTED", cell: cellUncommitted}

	// Detail-block headers carry no cell: the block renders pre-formatted model
	// rows, and these entries exist only so the detail grid obeys the same fit
	// policy as the status table. LIST drops first; MODEL then elides to a floor
	// so the token group outlives it; the token group drops whole next (rank 4);
	// TIME and COST are unelidable, so they render whole or drop whole.
	colModel = worktreeColumn{header: "MODEL", shrinkRank: 2, floor: 12}
	colTime  = worktreeColumn{header: "TIME", rightAlign: true, shrinkRank: 3, floor: 6, unelidable: true}
)

// tokenColumns builds the token group's grid columns from detailTokenMeta, so a
// header cannot drift from the cell under it. The group stands or falls together
// in the width fit, because a hit rate alone — without the counts it comes from —
// says nothing.
func tokenColumns() []worktreeColumn {
	cols := make([]worktreeColumn, len(detailTokenMeta))
	for i, d := range detailTokenMeta {
		cols[i] = worktreeColumn{header: d.glyph + " " + d.label, rightAlign: true, shrinkRank: 4}
	}
	return cols
}

// coreColumns is the shared prefix of every status schema: identity, tracking,
// activity, cost and the temp countdown. statusColumns appends the grouped
// INTEGRATIONS cell; --wide replaces it with one column per capability, so a
// new core column reaches both.
var coreColumns = []worktreeColumn{colPath, colBranch, colUpstream, colLastUsed, colAge, colActive, colCost, colStatus, colTemp}

// statusColumns is the default status schema; tests and the right-align choice
// derive from it so the header contract has one source.
var statusColumns = append(slices.Clone(coreColumns), colIntegrations)

// allColumns is every column a grid can render: the status columns, the gc
// picker's UNCOMMITTED, the detail block's columns, and LIST. The fit policy is
// derived from columnRegistry(), which adds the capability columns.
func allColumns() []worktreeColumn {
	cols := append(slices.Clone(statusColumns), colUncommitted)
	// colList is data-dependent in the printed schemas (see withListColumn) but
	// always registered, so the width policy knows its rank and its unelidable
	// rule before any row decides to show it.
	return append(append(cols, detailColumns()...), colList)
}

// columnRegistry maps header names to their column definition. It includes
// allColumns plus every capability column, so the shrink logic can look up
// any column's rank and floor by header name. A function (not a package var)
// so the registry has no hidden ordering dependency on package initialization
// and the slice cannot be mutated at runtime.
func columnRegistry() map[string]worktreeColumn { return columnRegistryFor(harness.Capabilities()) }

// fixedStyledColumns are the headers that must carry a style key: the columns
// whose presentation is not plain data. Init panics if the registry loses a
// style key, so a future column edit cannot silently unstyle a styled header.
// The list is a literal, never registry state, so it cannot be mutated and
// each entry names its column directly — duplicate style key stays beside the
// column that carries it.
var fixedStyledColumns = []string{
	colStatus.header,
	colTemp.header,
	colUpstream.header,
	colCost.header,
	colList.header,
	colBranch.header,
	colLastUsed.header,
}

func init() {
	// WHY (an eager guard, not registry state): capability ids become --wide
	// headers; a collision with a core header must fail at startup, not at the
	// first status render. Go initializes the agent/capability descriptors
	// before init runs. The same pass guards that every fixed styled column
	// still carries a style key.
	registry := columnRegistry()
	for _, h := range fixedStyledColumns {
		if registry[h].style == stylePlain {
			panic(fmt.Sprintf("styled header %q has no style key", h))
		}
	}
}

// columnRegistryFor builds the registry for the given capabilities and panics
// when a capability header would overwrite a core column. The capability list
// is a parameter so the collision guard is testable with a synthetic entry.
func columnRegistryFor(caps []harness.Capability) map[string]worktreeColumn {
	cols := allColumns()
	r := make(map[string]worktreeColumn, len(cols)+len(caps))
	core := make(map[string]bool, len(cols))
	for _, c := range cols {
		r[c.header] = c
		core[c.header] = true
	}
	for _, c := range caps {
		col := capabilityColumn(c)
		if core[col.header] {
			panic(fmt.Sprintf("capability %q collides with core column %q", c.ID(), col.header))
		}
		r[col.header] = col
	}
	return r
}

// capabilityColumn is the --wide projection of one harness capability: one
// column per capability, generated from the registry so the schema never
// grows by hand. It stays at root (per #15, held until #16) because it
// produces the root worktreeColumn type; the capability itself lives in
// internal/harness.
func capabilityColumn(c harness.Capability) worktreeColumn {
	return worktreeColumn{
		header: strings.ToUpper(c.ID()),
		cell: func(w core.Worktree, ctx columnContext) string {
			return harness.WideText(w.Caps[c.ID()], harness.Applicable(ctx.active, c.ID()))
		},
		// Rank 1 elides capability columns before any core column gives up
		// width; the grouped INTEGRATIONS cell covers narrow terminals, so
		// --wide columns are a luxury, not a necessity. Floor 0 makes the
		// elision whole-column: a capability column is dropped, never rendered
		// as a sliver, so a budget that fits no capability column yields the
		// core columns alone.
		shrinkRank: 1,
	}
}

func columnHeaders(cols []worktreeColumn) []string {
	headers := make([]string, len(cols))
	for i, c := range cols {
		headers[i] = c.header
	}
	return headers
}

func columnRightAligns(cols []worktreeColumn) []string {
	var right []string
	for _, c := range cols {
		if c.rightAlign {
			right = append(right, c.header)
		}
	}
	return right
}

// gridRows projects worktrees through a column selection; it is the only place
// a table's cells are produced, so status and the gc picker share one schema.
func gridRows(cols []worktreeColumn, wts []core.Worktree, ctx columnContext) [][]string {
	// WHY here, not in the caller: a caller that forgot applicability would
	// render every INTEGRATIONS cell as "-" with no error.
	ctx.active = harness.ActiveCapabilities(wts)
	rows := make([][]string, 0, len(wts))
	for _, w := range wts {
		row := make([]string, len(cols))
		for i, c := range cols {
			row[i] = c.cell(w, ctx)
		}
		rows = append(rows, row)
	}
	return rows
}

// statusColumnsFor picks the schema: the compact grouped default, or the
// --wide view that expands every registered capability into its own column.
// Both share coreColumns and the wide tail comes from the capability registry,
// so no core list is hand-maintained twice. Column order in --wide follows
// harness.Capabilities(): project integrations first (chunkhound, mcp), then agents in
// agents() order (pi, claude). Reordering agents() changes the column order.
func statusColumnsFor(wide bool) []worktreeColumn {
	if !wide {
		return slices.Clone(statusColumns)
	}
	cols := slices.Clone(coreColumns)
	for _, c := range harness.Capabilities() {
		cols = append(cols, capabilityColumn(c))
	}
	return cols
}

// statusSchema is the status table's printed schema: the chosen columns plus
// the data-dependent LIST column beside COST when any worktree carries a list
// price. One function, so the renderer and the legend cannot disagree.
func statusSchema(wide bool, wts []core.Worktree) []worktreeColumn {
	return withListColumn(statusColumnsFor(wide), repoShowsList(wts))
}

// repoShowsList reports whether any worktree carries a list price, so the table
// grows its LIST column only when it has a value to show. A column of dashes is
// noise, so the schema follows the data, exactly as the capability columns do.
func repoShowsList(wts []core.Worktree) bool {
	for _, w := range wts {
		if usage.PairShowsList(w.Cost()) {
			return true
		}
	}
	return false
}

// withListColumn inserts the data-dependent LIST column beside COST. A schema
// without COST is returned unchanged, so any caller can pass any schema. The
// head is cloned, so a caller's slice (often a package-level schema) is never
// mutated through append.
func withListColumn(cols []worktreeColumn, show bool) []worktreeColumn {
	i := slices.IndexFunc(cols, func(c worktreeColumn) bool { return c.header == colCost.header })
	if !show || i < 0 {
		return cols
	}
	out := slices.Clone(cols[:i+1])
	return append(append(out, colList), cols[i+1:]...)
}

// printStatusTable renders the fitted status table from one fit. The caller
// computes the fit once and passes it to both this renderer and the legend, so
// grid projection and column sizing happen once and the legend explains exactly
// the columns that render. Styling and elision follow the same pipeline as
// emitGrid, so output is byte-identical to the un-shared path.
// printFittedGrid renders a precomputed fit through the shared grid pipeline,
// so the table and detail emit byte-identical output from one renderer.
func printFittedGrid(cols []worktreeColumn, rows [][]string, widths []int, colorMode string, seen map[string]bool) {
	headers, rows, widths, aligns := fittedGrid(cols, rows, widths, seen)
	emitGrid(headers, rows, widths, aligns, colorMode, statusCellRenderer(columnRegistry()))
}

func printStatusTable(fit tableFit, colorMode string, seen map[string]bool) {
	printFittedGrid(fit.cols, fit.rows, fit.widths, colorMode, seen)
}

// fittedGrid lays out a precomputed fit through the shared layoutGrid pipeline.
func fittedGrid(cols []worktreeColumn, rows [][]string, widths []int, seen map[string]bool) ([]string, [][]string, []int, []lipgloss.Position) {
	return layoutGrid(columnHeaders(cols), rows, widths, columnRightAligns(cols), seen)
}

// costLegend is the disclosure the rendered cost columns need: the "~"
// estimate reasons the table carries and whether its LIST column survives the
// width fit. The detail block's own legend is computed by printStatusDetail
// from the same fitDetailBlock result it renders with, so the breakdown needs
// no separate legend struct here.
type costLegend struct {
	tableReasons usage.EstimateReasons
	list         bool
	partial      bool
}

// tableFit is the status table's width fit plus its legend needs. One fit
// serves the renderer and the legend pass, so the two cannot disagree about
// what the table renders.
type tableFit struct {
	cols    []worktreeColumn      // the schema the fit resolved
	rows    [][]string            // projected rows (aligned to cols)
	widths  []int                 // fitted widths; 0 means the column dropped
	reasons usage.EstimateReasons // estimate reasons among the visible cost cells
	list    bool                  // the LIST column survives
	partial bool                  // a partial "~" ACTIVE marker renders
}

// fitTable fits the status schema once: project the rows, size the columns,
// then fold the legend needs into the same result. Callers pass one fit to
// both the renderer and the legend, so a dropped column cannot leave a legend
// with nothing to explain.
func fitTable(cols []worktreeColumn, wts []core.Worktree, ctx columnContext, budget int) tableFit {
	var f tableFit
	f.cols = cols
	f.rows = gridRows(cols, wts, ctx)
	f.widths = columnWidths(columnHeaders(cols), f.rows, budget)
	if f.kept(colCost.header) {
		for _, w := range wts {
			f.reasons = f.reasons.Merge(usage.CostReasons(w.Cost()))
		}
	}
	f.list = f.kept(colList.header)
	f.partial = f.kept(colActive.header) && anyPartialActive(wts)
	return f
}

// kept reports whether the named column survived the width fit. It delegates
// to keptAt, the single kept-column implementation shared with the detail block.
func (f tableFit) kept(header string) bool {
	return keptAt(f.cols, f.widths, header)
}

// legend narrows the fit to the cost disclosure it needs.
func (f tableFit) legend() costLegend {
	return costLegend{tableReasons: f.reasons, list: f.list, partial: f.partial}
}

// anyPartialActive reports whether any table row renders a partial "~" ACTIVE
// value, so the legend never explains a marker that cannot render.
func anyPartialActive(wts []core.Worktree) bool {
	for _, w := range wts {
		if _, marked := activeCellValue(w); marked {
			return true
		}
	}
	return false
}

// legendEntry is one labeled clause: the label names the thing, the text explains
// it, and both stay apart so every "=" can share one column (see legendLines).
type legendEntry struct{ label, text string }

// legendGroup is a titled group of clauses. The title prints alone, then its
// clauses indent under it, so a group heading never reads as another clause. An
// empty title prints its clauses flush left: the LIST line and the "~" caveats
// belong to no group.
type legendGroup struct {
	title string
	items []legendEntry
}

// listLegend is the LIST column's SSOT explanation, shared by printCostLegend
// and printDetailLegend so each block explains its own LIST column.
var listLegend = legendEntry{"list", "pay-as-you-go price of the same tokens"}

// estimateLabel is the shared label of the "~" caveat clauses. Each reason text
// stays its own SSOT constant in rates.go / usage.go. partialLabel shares the
// same "not exact" glyph but names loss, not an assumption.
const (
	estimateLabel = "~ estimated"
	partialLabel  = "~ partial"
	partialLegend = "unreadable session records may change this value"
)

// legendIndent nests a titled group's clauses under its heading.
const legendIndent = "  "

// indent is a group's clause indent: two cells under a title, none without one.
func (g legendGroup) indent() string {
	if g.title == "" {
		return ""
	}
	return legendIndent
}

// legendLines lays out one legend from its groups: labels padded to the widest
// rendered label across every group, so all "=" share one column whether or not
// a clause sits under a title, then the text. width<=0 prints each clause whole.
func legendLines(groups []legendGroup, width int) []string {
	label := 0
	for _, g := range groups {
		for _, e := range g.items {
			label = max(label, dispWidth(g.indent()+e.label))
		}
	}
	var lines []string
	for _, g := range groups {
		if g.title != "" {
			lines = append(lines, g.title)
		}
		for _, e := range g.items {
			named := g.indent() + e.label
			prefix := named + strings.Repeat(" ", label-dispWidth(named)) + " = "
			lines = append(lines, hangWrapped(prefix, e.text, width)...)
		}
	}
	return lines
}

// hangWrapped puts prefix before the first text line and indents each
// continuation line to the text column, so wrapping never splits the block's
// "=" alignment. A width too small for the prefix falls back to plain wrapping.
func hangWrapped(prefix, text string, width int) []string {
	avail := width - dispWidth(prefix)
	if width <= 0 || avail <= 0 {
		return wrapWords(prefix+text, width)
	}
	parts := wrapWords(text, avail)
	indent := strings.Repeat(" ", dispWidth(prefix))
	for i := 1; i < len(parts); i++ {
		parts[i] = indent + parts[i]
	}
	parts[0] = prefix + parts[0]
	return parts
}

// printCostLegend discloses, once under the table, the caveats the rendered
// cost columns rest on: what LIST holds, then each assumed price a "~" cell
// in the table rests on. Detail marks print under the breakdown (see
// printDetailLegend), so each mark is explained beside the cells that carry
// it. The reason texts are SSOT constants, so the explanation cannot
// drift from the mark it explains. A table with reported prices and no LIST
// column prints nothing here, and one kind of estimate prints only its line.
// The LIST line prints under both blocks when both render the column, so the
// table scanner never meets an unexplained second price.
func printCostLegend(l costLegend, colorMode string, budget int) {
	if !l.tableReasons.Any() && !l.list && !l.partial {
		return
	}
	fmt.Println()
	printLegend(legendLines([]legendGroup{tableCostLegend(l)}, budget), colorMode)
}

// tableCostLegend builds the untitled cost clauses in display order.
func tableCostLegend(l costLegend) legendGroup {
	var group legendGroup
	if l.list {
		group.items = append(group.items, listLegend)
	}
	if l.partial {
		group.items = append(group.items, legendEntry{partialLabel, partialLegend})
	}
	if l.tableReasons.Cache {
		group.items = append(group.items, legendEntry{estimateLabel, usage.EstimateCacheWriteLifetime})
	}
	if l.tableReasons.Overage {
		group.items = append(group.items, legendEntry{estimateLabel, usage.EstimateSubscriptionOverage})
	}
	return group
}
