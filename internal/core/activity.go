package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"wtm/internal/git"
)

// activity.go — the pure activity predicates and scans: the worktree activity
// methods, the session-age guards, and the filesystem/git modification-time
// scanning shared by status and gc. The orchestration guards and collectors
// (guardPermanentActivity, worktreeLastUsed, freshWorktreeActivity, collectActivity)
// stay in the root package because they drive progress and session indexing.

// UnverifiedSession is unattributable activity. A zero age can hide any use;
// directory symlinks have zero age because appends do not change directory mtimes.
type UnverifiedSession struct {
	Path    string
	ModTime time.Time
}

// BlocksRemoval reports whether this session blocks removal of a candidate
// whose newest known activity is knownNewest.
func (u UnverifiedSession) BlocksRemoval(knownNewest time.Time) bool {
	return u.ModTime.IsZero() || u.ModTime.After(knownNewest)
}

// HasUnknownAgeSession reports whether any session has an unknown age (zero
// ModTime), which blocks removal because it may hide recent use.
func HasUnknownAgeSession(unknown []UnverifiedSession) bool {
	for _, u := range unknown {
		if u.ModTime.IsZero() {
			return true
		}
	}
	return false
}

// NewestKnownSession returns the newest known modification time among sessions;
// a zero time means none are known.
func NewestKnownSession(unknown []UnverifiedSession) time.Time {
	var newest time.Time
	for _, u := range unknown {
		if u.ModTime.After(newest) {
			newest = u.ModTime
		}
	}
	return newest
}

// UpdateNewest folds path's modification time into target.
func UpdateNewest(target *time.Time, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("activity stat %s: %w", path, err)
	}
	if info.ModTime().After(*target) {
		*target = info.ModTime()
	}
	return nil
}

// ScanGitModTimes scans the index, head commit, and changed-file times into
// newest; strict fails on the first unreadable source.
func ScanGitModTimes(path string, newest *time.Time, strict bool) error {
	if err := scanIndexTime(path, newest); err != nil && strict {
		return err
	}
	if err := scanCommitTime(path, newest); err != nil && strict {
		return err
	}
	return scanChangedFileTimes(path, newest, strict)
}

func scanCommitTime(path string, newest *time.Time) error {
	out, err := git.Run(path, "log", "-1", "--format=%ct")
	if err != nil {
		return err
	}
	s, err := strconv.ParseInt(out, 10, 64)
	if err != nil {
		return fmt.Errorf("parse git commit time: %w", err)
	}
	if commit := time.Unix(s, 0); commit.After(*newest) {
		*newest = commit
	}
	return nil
}

// changedActivityFiles includes staged files but not staged deletions: their
// activity survives in the private index, while missing unstaged files fail closed.
func changedActivityFiles(path string) (string, error) {
	out, err := git.Run(path, "--no-optional-locks", "ls-files", "-m", "-o", "--exclude-standard", "-z")
	if err != nil {
		return "", err
	}
	staged, err := git.Run(path, "--no-optional-locks", "diff", "--cached", "--name-only", "--diff-filter=d", "-z")
	return out + "\x00" + staged, err
}

// scanChangedFileTimes folds each changed file's mtime into newest; a vanished
// file fails closed under strict with an actionable message.
func scanChangedFileTimes(path string, newest *time.Time, strict bool) error {
	out, err := changedActivityFiles(path)
	if err != nil {
		return err
	}
	for _, rel := range strings.Split(out, "\x00") {
		if rel != "" && !strings.HasPrefix(rel, ".chunkhound") {
			if err := UpdateNewest(newest, filepath.Join(path, rel)); err != nil && strict {
				if errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("%w; commit or restore the deleted file, or remove the checkout explicitly", err)
				}
				return err
			}
		}
	}
	return nil
}

// scanIndexTime folds the private index file's mtime into newest. The private
// index records staging, including deletion with no remaining file; read-only
// Git queries must not refresh it and restart the idle window.
func scanIndexTime(path string, newest *time.Time) error {
	dir, err := git.GitPrivateDir(path)
	if err != nil {
		return err
	}
	return UpdateNewest(newest, filepath.Join(dir, "index"))
}
