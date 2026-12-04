package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"wtm/internal/fs"
)

const defaultUnusedDays = 90

type settings struct {
	UnusedTTL string `json:"unusedTTL"`
}

func wtmDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".wtm"), nil
}

// wtmFilePath resolves a file directly inside ~/.wtm — the SSOT for the store
// layout shared by settings.json and temp.json and their lock files.
func wtmFilePath(name string) (string, error) {
	dir, err := wtmDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}

func settingsPath() (string, error) { return wtmFilePath("settings.json") }

func settingsLockPath() (string, error) { return wtmFilePath("settings.lock") }

// defaultSettings is the SSOT for settings when no file exists.
func defaultSettings() settings {
	return settings{UnusedTTL: fmt.Sprintf("%dd", defaultUnusedDays)}
}

func ttlDays(s string) (int, error) {
	if !strings.HasSuffix(s, "d") || len(s) < 2 {
		return 0, fmt.Errorf("unusedTTL must be positive whole days (e.g. 90d)")
	}
	digits := strings.TrimSuffix(s, "d")
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("unusedTTL must be positive whole days (e.g. 90d)")
		}
	}
	n, err := strconv.Atoi(digits)
	// WHY: day bound keeps days*24h inside int64 (overflow-safe).
	if err != nil || n < 1 || n > int((1<<63-1)/int64(24*time.Hour)) {
		return 0, fmt.Errorf("unusedTTL out of range: %q", s)
	}
	return n, nil
}

func decodeSettings(data []byte, p string) (settings, error) {
	var s settings
	dec := json.NewDecoder(bytes.NewReader(data))
	// Forward-compat: ignore unknown keys; trailing-data reject below still applies.
	if err := dec.Decode(&s); err != nil {
		return s, fmt.Errorf("%s: %w", p, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return s, fmt.Errorf("%s: trailing JSON data", p)
	}
	if _, err := ttlDays(s.UnusedTTL); err != nil {
		return s, fmt.Errorf("%s: %w", p, err)
	}
	return s, nil
}

// loadSettings reads settings.json. The guarded read (fs.ReadControlFile) lets a
// concurrent `config set` atomically replace the file; its handle shares delete
// on Windows (internal/fs/open_windows.go), and POSIX rename preserves open handles.
func loadSettings() (settings, string, error) {
	p, err := settingsPath()
	if err != nil {
		return settings{}, "", err
	}
	data, err := fs.ReadControlFile(p)
	if os.IsNotExist(err) {
		return defaultSettings(), p, nil
	}
	if err != nil {
		return settings{}, p, err
	}
	s, err := decodeSettings(data, p)
	return s, p, err
}

func unusedDuration() (time.Duration, error) {
	s, _, err := loadSettings()
	if err != nil {
		return 0, err
	}
	days, err := ttlDays(s.UnusedTTL)
	return time.Duration(days) * 24 * time.Hour, err
}

func cmdConfigSet(val string) error {
	// Invalid TTL is user input, so it is a usage error (exit 2), not a write
	// failure: nothing on disk should change for a rejected value.
	if _, err := ttlDays(val); err != nil {
		return usagef("%v", err)
	}
	p, err := settingsPath()
	if err != nil {
		return err
	}
	return writeSettings(p, val)
}

// writeSettings serializes the whole read-merge-write under the settings lock so
// concurrent writers cannot lose an update (read-then-replace). Reader safety is
// separate: reads go through fs.ReadControlFile (fs.OpenNoBlock), whose handle shares
// delete, so they never block the rename.
func writeSettings(p, val string) error {
	lock, err := settingsLockPath()
	if err != nil {
		return err
	}
	return fs.WithFileLock(lock, func() error {
		return writeSettingsLocked(p, val)
	})
}

// writeSettingsLocked merges unusedTTL into the settings map, preserving
// unknown keys so a round-trip cannot drop forward-compat fields
// (decodeSettings tolerates them). A corrupt existing file is an explicit
// (exit 1) error, not a usage one. Callers must hold the settings lock.
func writeSettingsLocked(p, val string) error {
	m, err := readSettingsMapUnlocked(p)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	m["unusedTTL"] = raw
	// Map keys marshal sorted, so output is byte-stable even with unknown keys.
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	// fs.WriteFileAtomic creates the directory itself, so no MkdirAll here: a
	// truncated settings file would break every command that reads it.
	return fs.WriteFileAtomic(p, append(data, '\n'), 0o600)
}

func readSettingsMapUnlocked(p string) (map[string]json.RawMessage, error) {
	m := map[string]json.RawMessage{}
	if data, err := fs.ReadControlFile(p); err == nil {
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	// A top-level JSON null unmarshals into a nil map without error; assigning
	// to it panics, so a corrupt file must still surface as an explicit error.
	if m == nil {
		return nil, fmt.Errorf("%s: want a settings object", p)
	}
	return m, nil
}

func cmdConfigGet(g *globals) error {
	s, p, err := loadSettings()
	if err != nil {
		return err
	}
	if g.json {
		return fs.PrintJSON(struct {
			Path      string `json:"path"`
			UnusedTTL string `json:"unusedTTL"`
		}{p, s.UnusedTTL})
	}
	fmt.Printf("path: %s\nunusedTTL: %s\n", p, s.UnusedTTL)
	return nil
}

func cmdConfig(g *globals, args []string) error {
	fs := subFlags("config", g)
	pos, err := parseSub(fs, g, args)
	if err != nil {
		return err
	}
	if len(pos) == 3 && pos[0] == "set" && pos[1] == "unusedTTL" {
		return cmdConfigSet(pos[2])
	}
	if len(pos) != 0 {
		return usagef("config: use 'config' or 'config set unusedTTL <Nd>'")
	}
	return cmdConfigGet(g)
}
