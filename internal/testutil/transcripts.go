package testutil

import (
	"fmt"
	"strings"
)

// ClaudeTranscript is a minimal Claude session: a cwd-less metadata record
// before the user record that carries the owner cwd.
func ClaudeTranscript(wtPath string) string {
	return "{\"type\":\"queue-operation\",\"operation\":\"dequeue\",\"cwd\":null}\n" +
		fmt.Sprintf("{\"type\":\"user\",\"cwd\":%q,\"message\":{\"role\":\"user\",\"content\":\"seed\"}}\n", wtPath)
}

// CwdAfterRecords builds a Claude transcript with `before` cwd-less metadata
// records before the user record that carries the owner cwd.
func CwdAfterRecords(owner string, before int) string {
	var b strings.Builder
	for i := 0; i < before; i++ {
		b.WriteString("{\"type\":\"queue-operation\",\"operation\":\"dequeue\",\"cwd\":null}\n")
	}
	fmt.Fprintf(&b, "{\"type\":\"user\",\"cwd\":%q,\"message\":{\"role\":\"user\",\"content\":\"seed\"}}\n", owner)
	return b.String()
}
