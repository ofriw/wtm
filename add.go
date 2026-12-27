package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"wtm/internal/core"
	"wtm/internal/fs"
	"wtm/internal/git"
	"wtm/internal/harness"
)

// add.go — create a worktree, then seed it with the source's agent harness and
// ChunkHound workspace.

type addOptions struct {
	path    string // explicit directory override; empty derives a sibling path
	start   string
	from    string
	noIndex bool
	temp    bool   // ephemeral: branch as tmp/<name>, recorded for gc to reclaim
	ttl     string // idle window for a temp worktree; implies temp
}

type addResult struct {
	Path      string  `json:"path"`
	Branch    string  `json:"branch"`
	Base      string  `json:"base"`
	Source    string  `json:"source"`
	Indexed   bool    `json:"indexed"`
	Attached  bool    `json:"attached"`
	Temp      bool    `json:"temp"`
	TTL       string  `json:"ttl,omitempty"`
	ExpiresAt *string `json:"expiresAt,omitempty"`
}

func cmdAdd(g *globals, args []string) error {
	fs := subFlags("add", g)
	var o addOptions
	bindAddFlags(fs, &o)
	pos, err := parseSub(fs, g, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || len(pos) > 2 {
		return usagef("add: want <branch> [<start-point>]")
	}
	if len(pos) == 2 {
		o.start = pos[1]
	}
	resolveAddOptions(&o)
	return addWorktree(g, pos[0], o)
}

// resolveAddOptions applies derived flag implications after parsing.
func resolveAddOptions(o *addOptions) {
	// A TTL implies temp so the requested window cannot be silently ignored.
	o.temp = o.temp || o.ttl != ""
}

func bindAddFlags(fs *flag.FlagSet, o *addOptions) {
	fs.StringVar(&o.path, "p", "", "worktree directory (default: sibling of the current worktree)")
	fs.StringVar(&o.path, "path", "", "alias of -p")
	fs.StringVar(&o.from, "from", "", "source worktree to seed from (default: for a new branch with no start-point, a usable default-branch worktree; else the worktree at the start-point, or the main worktree)")
	fs.BoolVar(&o.noIndex, "no-index", false, "skip chunkhound index after seeding (also skipped when chunkhound is absent)")
	fs.BoolVar(&o.temp, "temp", false, "ephemeral worktree on a tmp/ branch that gc reclaims once idle")
	fs.StringVar(&o.ttl, "ttl", "", "temp idle window (e.g. 30m, 1h, 7d); implies --temp; temp defaults to 1h")
}

// tempTTL resolves the idle window for an add: zero when not temp, the default
// when temp without --ttl, else the parsed --ttl.
func tempTTL(o addOptions) (time.Duration, error) {
	if !o.temp {
		return 0, nil
	}
	if o.ttl == "" {
		return defaultTempTTL, nil
	}
	return parseTTL(o.ttl)
}

func seedWorktree(src, path string, noIndex bool) (bool, error) {
	if err := harness.CopyHarness(src, path); err != nil {
		return false, fmt.Errorf("copy agent harness: %w", err)
	}
	if err := harness.CopyChunkHound(src, path); err != nil {
		return false, fmt.Errorf("copy ChunkHound workspace: %w", err)
	}
	if err := harness.RewriteRootGuard(path); err != nil {
		return false, err
	}
	if err := harness.PatchDatabasePath(src, path); err != nil {
		return false, err
	}
	return indexSeed(path, noIndex)
}

// indexSeed refreshes the seeded db unless indexing is opted out or chunkhound
// is absent. A missing binary is not an error — ChunkHound is optional — but a
// seeded workspace means the project does use it, so the skip is disclosed.
func indexSeed(path string, noIndex bool) (bool, error) {
	if noIndex {
		return false, nil
	}
	switch err := harness.RunIndex(path); {
	case errors.Is(err, harness.ErrNoChunkHound):
		warnIfChunkHoundExpected(path)
		return false, nil
	case err != nil:
		return false, err
	default:
		return true, nil
	}
}

// warnIfChunkHoundExpected warns that indexing was skipped for a worktree that
// carries a ChunkHound workspace, whose copied db is therefore not refreshed.
func warnIfChunkHoundExpected(path string) {
	if harness.HasChunkHoundWorkspace(path) {
		warnf("chunkhound not on PATH; skipped indexing %s; search results for this worktree may be stale", path)
	}
}

// seedSource is the worktree chosen for seeding, whether it is a fallback for
// a start-point with no checkout, the tree-difference notice, and whether the
// committed trees differ. The warning is emitted after indexing so it can also
// state the index outcome.
type seedSource struct {
	path     string
	fallback bool
	note     string
	differs  bool
}

// resolveAddSource picks the worktree to seed from. An explicit --from wins.
// For the implicit default start-point the default-branch worktree wins, even
// when its HEAD differs, because it carries the harness the user works with.
// Otherwise the worktree at the start-point wins, with the main worktree as
// fallback. A differing tree is disclosed after indexing, when index state is
// known. defaultName is empty for an explicit start-point and for attach.
func resolveAddSource(root string, wts []git.Worktree, base, from, target, defaultName string) (seedSource, error) {
	if from != "" {
		src, err := fs.CanonicalAbs(from)
		if err != nil {
			return seedSource{}, err
		}
		if !fs.Exists(src) {
			return seedSource{}, fmt.Errorf("--from %s: not found", src)
		}
		return seedSource{path: src}, nil
	}
	if defaultName != "" {
		if w, ok := defaultBranchWorktree(wts, defaultName, target); ok {
			src := fs.Canonical(w.Path)
			note, differs := seedNotice(root, src, base, defaultName)
			return seedSource{path: src, note: note, differs: differs}, nil
		}
	}
	if src, ok := worktreeAt(root, wts, base, target); ok {
		return seedSource{path: src}, nil
	}
	src := fs.Canonical(root)
	note, differs := seedNotice(root, src, base, "")
	return seedSource{path: src, fallback: true, note: note, differs: differs}, nil
}

// seedNotice returns why a differing seed tree does not match base, and whether
// the committed trees differ. Equal committed trees stay silent and report
// differs=false, so no caller can claim staleness from wording. It compares
// base^{tree} with the source HEAD^{tree}; live and ignored files are out of
// scope because git cannot carry them between worktrees.
func seedNotice(root, src, base, branch string) (string, bool) {
	want, err := git.Run(root, "rev-parse", "--verify", "--quiet", "--end-of-options", base+"^{tree}")
	if err != nil {
		return "", false
	}
	if got, err := git.Run(src, "rev-parse", "--verify", "--quiet", "HEAD^{tree}"); err != nil || got == want {
		return "", false
	}
	if branch == "" {
		return fmt.Sprintf("no usable worktree for %s; seeding from %s", base, src), true
	}
	return fmt.Sprintf("seeding from %s: default branch %s is checked out there, but the start-point is %s", src, branch, base), true
}

// seedable reports whether w can be a seed source: it needs a directory to copy
// from, a usable .git backlink, and must not be the checkout being created.
func seedable(w git.Worktree, target string) bool {
	return !w.Prunable &&
		fs.Exists(w.Path) &&
		!git.WorktreeLinkMissing(w.Path) &&
		fs.Canonical(w.Path) != target
}

// defaultBranchWorktree returns the first usable worktree that has branch
// checked out. Entries arrive primary-first, then linked by path (internal/git/git.go), so
// the primary wins; otherwise the lowest path wins.
func defaultBranchWorktree(wts []git.Worktree, branch, target string) (git.Worktree, bool) {
	for _, w := range wts {
		if w.Branch == branch && seedable(w, target) {
			return w, true
		}
	}
	return git.Worktree{}, false
}

// warnSeedSource discloses the real seed source. A missing checkout is normal
// for attach, so the reason is phrased without implying a broken state. The
// stale suffix needs a differing committed tree: --no-index over a copied index
// is only stale relative to base when the trees differ. A missing db makes no
// claim, and a refreshed one already matches.
func warnSeedSource(source seedSource, base string, attach, noIndex, hadIndex bool) {
	note := source.note
	if attach && source.fallback {
		note = fmt.Sprintf("branch %s is not checked out; seeding from %s", base, fs.Canonical(source.path))
	}
	if note == "" {
		return
	}
	if source.differs && noIndex && hadIndex {
		note += "; the copied ChunkHound index is stale: indexing was skipped"
	}
	warnf("%s", note)
}

// worktreeAt returns the existing worktree checked out at base. It prefers the
// worktree whose branch is base's branch, then any worktree at the same commit;
// both require a commit match, so a diverged branch of the same name never
// masquerades as the start-point. The checkout being created and unusable
// entries are excluded by seedable.
func worktreeAt(root string, wts []git.Worktree, base, target string) (string, bool) {
	commit, err := git.Run(root, "rev-parse", "--verify", "--quiet", base+"^{commit}")
	if err != nil {
		return "", false
	}
	branch := baseBranchName(root, base)
	exact, same := "", ""
	for _, w := range wts {
		if !seedable(w, target) || w.HEAD != commit {
			continue
		}
		p := fs.Canonical(w.Path)
		if branch != "" && w.Branch == branch {
			exact = p
			break
		}
		if same == "" {
			same = p
		}
	}
	if exact != "" {
		return exact, true
	}
	return same, same != ""
}

// baseBranchName maps a start-point ref to its short branch name: refs/heads/x
// and refs/remotes/<remote>/x both yield x; a tag or raw commit yields "".
func baseBranchName(root, base string) string {
	ref, err := git.Run(root, "rev-parse", "--symbolic-full-name", base)
	if err != nil {
		return ""
	}
	if b, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		return b
	}
	if rest, ok := strings.CutPrefix(ref, "refs/remotes/"); ok {
		if _, b, ok := strings.Cut(rest, "/"); ok {
			return b
		}
	}
	return ""
}

// locationBase is where sibling worktrees live: the parent of the worktree the
// user is in when it belongs to the target repo, else the parent of the repo's
// main worktree. Never the cwd itself — a worktree created under the cwd nests
// inside another and breaks IDE watchers and test runners.
func locationBase(root string, wts []git.Worktree) string {
	fallback := filepath.Dir(fs.Canonical(root))
	cwd, err := os.Getwd()
	if err != nil {
		return fallback
	}
	top, err := git.GitTopLevel(cwd)
	if err != nil {
		return fallback
	}
	top = fs.Canonical(top)
	for _, w := range wts {
		if fs.Canonical(w.Path) == top {
			return filepath.Dir(top)
		}
	}
	return fallback
}

// resolveAddTarget picks the checkout directory: canonical --path or a derived
// sibling, then one nesting guard shared by both.
func resolveAddTarget(root string, wts []git.Worktree, branch, override string) (string, error) {
	var target string
	if override != "" {
		abs, err := fs.CanonicalAbs(override)
		if err != nil {
			return "", err
		}
		target = abs
	} else {
		target = filepath.Join(locationBase(root, wts), core.DeriveDirName(core.ProjectName(wts), branch))
	}
	// The derived path shares this guard: locationBase can return a directory
	// inside another worktree when the current worktree is nested.
	if parent, nested := core.NestedIn(target, wts); nested {
		return "", usagef("add: refusing to create a worktree inside %s; worktrees must be siblings, not nested", parent)
	}
	return target, nil
}

// rollbackAdd undoes a failed seed: pristine checkouts are removed, but any
// seeded content (even gitignored, e.g. a copied MCP config) is user-inspectable
// state, so the partial worktree survives and the caller is told to inspect it.
// A branch wtm attached belongs to the user and is never deleted; only a branch
// wtm created is rolled back with the checkout.
func rollbackAdd(root, path, branch string, attached bool, seedErr error) error {
	if attached {
		seedErr = fmt.Errorf("%w; the existing branch was left untouched", seedErr)
	}
	// --ignored keeps the check honest: a copied MCP config is ignored, yet is
	// exactly the seeded state a user must be able to inspect.
	changes, checkErr := git.Run(path, "status", "--porcelain", "--untracked-files=all", "--ignored")
	if checkErr != nil || changes != "" {
		return fmt.Errorf("%w; partial worktree kept at %s (branch %s); inspect it before removing", seedErr, path, branch)
	}
	if cleanup := git.WorktreeRemove(root, path); cleanup != nil {
		return fmt.Errorf("%w; partial worktree kept at %s (branch %s): %v", seedErr, path, branch, cleanup)
	}
	if !attached {
		if _, cleanup := git.Run(root, "branch", "-d", branch); cleanup != nil {
			return fmt.Errorf("%w; worktree removed but branch %s remains: %v", seedErr, branch, cleanup)
		}
	}
	return seedErr
}

func reportAddResult(g *globals, res addResult, ttl time.Duration) error {
	if g.json {
		// Machine contract: always emit canonical absolute paths regardless of
		// caller spelling; Windows 8.3 aliases (RUNNER~1) resolve to long form.
		if res.Path != "" {
			res.Path = fs.Canonical(res.Path)
		}
		if res.Source != "" {
			res.Source = fs.Canonical(res.Source)
		}
		return printJSON(res)
	}
	origin := "local"
	if strings.HasPrefix(res.Base, "refs/remotes/") {
		origin = "remote"
	}
	branch := res.Branch
	if res.Attached {
		branch += " (existing)"
	}
	// Relativize $HOME to ~ like status does, so human output never leaks an
	// absolute local path (the JSON form keeps canonical paths).
	fmt.Printf("worktree: %s\nbranch:   %s\nbase:     %s (%s)\nsource:   %s\nindexed:  %v\n",
		core.DisplayPath(res.Path), branch, res.Base, origin, core.DisplayPath(res.Source), res.Indexed)
	if res.Temp {
		fmt.Printf("temp:     true (expires in %s)\n", compactWindow(ttl))
	}
	return nil
}

type addParams struct {
	root, path, branch, base string
	source                   seedSource
	attach                   bool // branch exists and will be attached
	temp                     bool
	ttl                      time.Duration
}

func prepareAdd(g *globals, branchArg string, o addOptions) (addParams, error) {
	root, err := resolveRoot(g)
	if err != nil {
		return addParams{}, err
	}
	ttl, err := tempTTL(o)
	if err != nil {
		return addParams{}, addUsage(err)
	}
	branch, err := resolveAddBranch(root, branchArg, o.temp)
	if err != nil {
		return addParams{}, err
	}
	warnBranchConvention(branch.Name)
	return resolveAddParams(addParams{
		root:   root,
		branch: branch.Name,
		attach: branch.Exists,
		temp:   o.temp,
		ttl:    ttl,
	}, o)
}

func resolveAddParams(p addParams, o addOptions) (addParams, error) {
	wts, err := git.Worktrees(p.root)
	if err != nil {
		return addParams{}, err
	}
	if p.attach {
		// One branch cannot have two checkouts; name the blocker and a repair.
		for _, w := range wts {
			if w.Branch == p.branch {
				return addParams{}, occupiedErr(p.branch, w)
			}
		}
	}
	if p.path, err = resolveAddTarget(p.root, wts, p.branch, o.path); err != nil {
		return addParams{}, err
	}
	defaultName, err := resolveAddBase(&p, o.start)
	if err != nil {
		return addParams{}, err
	}
	p.source, err = resolveAddSource(p.root, wts, p.base, o.from, p.path, defaultName)
	if err != nil {
		return addParams{}, err
	}
	return p, nil
}

// resolveAddBase picks the base ref: an attachment's own branch ref (guarded
// against a contradictory start-point), else the requested or default
// start-point.
func resolveAddBase(p *addParams, start string) (string, error) {
	if p.attach {
		p.base = "refs/heads/" + p.branch
		if start == "" {
			return "", nil
		}
		return "", verifyAttachStart(p.root, p.branch, start)
	}
	if start == "" {
		name, remote := git.DefaultBranch(p.root)
		p.base = git.BaseRefForDefault(p.root, name, remote)
		return name, nil
	}
	if _, err := resolveStartPoint(p.root, start); err != nil {
		return "", err
	}
	p.base = start
	return "", nil
}

// resolveStartPoint validates a user-supplied start-point and returns its
// commit. An unresolvable value is a usage error, so create and attach share one
// exit contract.
func resolveStartPoint(root, start string) (string, error) {
	commit, err := git.Run(root, "rev-parse", "--verify", "--quiet", "--end-of-options", start+"^{commit}")
	if err != nil {
		return "", usagef("add: start-point %q is not a commit", start)
	}
	return commit, nil
}

// verifyAttachStart rejects a start-point that disagrees with the existing
// branch tip: attachment never rewinds. An unresolvable ref is a usage error;
// a valid ref that conflicts with repository state is an operational error.
func verifyAttachStart(root, branch, start string) error {
	tip, err := git.Run(root, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		return fmt.Errorf("add: cannot resolve branch %q: %w", branch, err)
	}
	commit, err := resolveStartPoint(root, start)
	if err != nil {
		return err
	}
	if commit != tip {
		return fmt.Errorf("add: start-point %q (%s) does not match existing branch %q (%s); refusing to attach",
			start, commit, branch, tip)
	}
	return nil
}

// occupiedErr names the blocking worktree and a repair the tool itself allows.
// fs.Canonical gives one spelling: git emits forward slashes on Windows and may
// report 8.3 aliases, while every other wtm path is canonical.
func occupiedErr(branch string, w git.Worktree) error {
	path := fs.Canonical(w.Path)
	if w.Prunable || !fs.Exists(path) {
		return fmt.Errorf("add: branch %q is already checked out at %s (missing; run git worktree prune)", branch, path)
	}
	if w.Main {
		return fmt.Errorf("add: branch %q is already checked out at the main worktree %s; switch it to another branch first", branch, path)
	}
	return fmt.Errorf("add: branch %q is already checked out at %s; remove that worktree first", branch, path)
}

// addUsage decorates an add failure with the command prefix. A typed usage error
// is preserved with %w so errors.Is still sees its cause (core.ErrAmbiguousBranch);
// any other error degrades to a plain usage failure, keeping exit code 2.
func addUsage(err error) error {
	var ue usageError
	if errors.As(err, &ue) {
		return fmt.Errorf("add: %w", err)
	}
	return usagef("add: %v", err)
}

// resolveAddBranch adopts an existing local branch with git's stored spelling,
// so normalization never duplicates Feature/X as feature/x. --temp never
// attaches: adopting a tmp/ branch would hand it to gc.
func resolveAddBranch(root, raw string, temp bool) (core.BranchChoice, error) {
	refs, err := git.LocalBranches(root)
	if err != nil {
		return core.BranchChoice{}, err
	}
	mode := core.BranchForAdd
	if temp {
		mode = core.BranchForTempAdd
	}
	branch, err := core.ResolveLocalBranch(refs, raw, mode)
	if err != nil {
		return core.BranchChoice{}, addUsage(err)
	}
	if temp && branch.Exists {
		return core.BranchChoice{}, fmt.Errorf("add: refusing --temp for existing branch %q; attach it without --temp, or remove the branch first", branch.Name)
	}
	return branch, nil
}

// addWorktree creates or attaches the branch's sibling checkout, then
// replicates the source's harness. Idempotent by construction: an existing
// path, or a branch that is checked out elsewhere, fails before anything is
// written; an existing free branch is attached, never recreated.
func addWorktree(g *globals, branchArg string, o addOptions) error {
	p, err := prepareAdd(g, branchArg, o)
	if err != nil {
		return err
	}
	if err := git.WorktreeAdd(p.root, p.path, p.branch, p.base, p.attach); err != nil {
		return err
	}
	hadIndex := harness.HasChunkHoundDB(p.source.path)
	indexed, err := seedWorktree(p.source.path, p.path, o.noIndex)
	if err != nil {
		return rollbackAdd(p.root, p.path, p.branch, p.attach, err)
	}
	warnSeedSource(p.source, p.base, p.attach, o.noIndex, hadIndex)
	res := addResult{Path: p.path, Branch: p.branch, Base: p.base, Source: p.source.path, Indexed: indexed, Attached: p.attach}
	trackAddTemp(p, &res)
	return reportAddResult(g, res, p.ttl)
}

// Record only after seeding: failed seeds or records leave durable checkouts.
// expiresAt equals the effective deadline only because seeding just finished,
// so lastUsed cannot exceed createdAt; status recomputes via tempDeadline,
// which stays the single source of truth for the deadline.
func trackAddTemp(p addParams, res *addResult) {
	if !p.temp {
		return
	}
	rec, err := recordTemp(p.path, p.branch, p.ttl)
	if err != nil {
		warnf("%s is not tracked as temp and will persist: %v", p.path, err)
		return
	}
	expires := formatTempDeadline(rec.CreatedAt.Add(p.ttl))
	res.Temp, res.TTL, res.ExpiresAt = true, p.ttl.String(), &expires
}

// recordTemp writes the store record for a freshly seeded temp worktree, keyed
// by canonical path so lookups from git, Pi and the filesystem compare equal.
func recordTemp(path, branch string, ttl time.Duration) (tempRecord, error) {
	return addTempRecord(path, tempRecord{CreatedAt: nowFunc(), TTL: ttl.String(), Branch: branch})
}
