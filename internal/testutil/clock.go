package testutil

import (
	"os"
	"time"
)

// NowEnv is the WTM_NOW clock seam (see root seam_env.go). Usage tests source
// their report instant from Now so the pin matches the root's nowFunc without
// importing the root package.
const NowEnv = "WTM_NOW"

// Now returns the pinned WTM_NOW clock when set, else the wall clock. The
// parse layout mirrors root nowFunc (fs.ParseRFC3339), so a fractional-seconds
// pin is honored identically instead of silently falling back to the wall clock.
func Now() time.Time {
	if raw := os.Getenv(NowEnv); raw != "" {
		if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return t
		}
	}
	return time.Now()
}
