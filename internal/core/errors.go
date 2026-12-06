package core

// UsageError maps to exit code 2. The root package aliases it so exit-code and
// display behavior is unchanged.
type UsageError string

func (e UsageError) Error() string { return string(e) }

// ErrAmbiguousBranch is a usage error so every command gives the same exit code
// when a request matches several branches only by case. The stored spelling is
// the repair, which makes the request a command-line mistake in all commands.
var ErrAmbiguousBranch = UsageError("matches multiple local branches by case")
