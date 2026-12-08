package agent

import (
	"bufio"
	"encoding/json"
	"io"
)

// session.go — the shared session-line protocol used by the session owners and
// the root session driver (runSessionDriver).

// Ownership comes from harness records, never lossy encoded directory names.
// Bound each record's memory; oversized records have unknown ownership.
// MaxSessionPrefix bounds the prefix used to classify a discarded record.
const (
	MaxSessionHeader = 4 << 20
	MaxSessionPrefix = 8 << 10
)

// MaxSessionOwnerRecords bounds the cwd scan: a cwd-less giant JSONL must not
// force a full scan per status. The owner arrives in the first records (queue
// metadata precedes it), so anything past the bound is unknown.
const MaxSessionOwnerRecords = 64

// piSessionOwner reads the first record's cwd; a clean EOF is not an error.
func piSessionOwner(r *bufio.Reader) (string, error) {
	line, _, _, err := SessionRecord(r)
	if err == io.EOF {
		err = nil
	}
	return recordCWD(line), err
}

// Claude can write queue metadata before the first record with a cwd.
func claudeSessionOwner(r *bufio.Reader) (string, error) {
	for n := 0; n < MaxSessionOwnerRecords; n++ {
		line, _, _, err := SessionRecord(r)
		if cwd := recordCWD(line); cwd != "" {
			return cwd, nil
		}
		if err == io.EOF {
			return "", nil
		}
		if err != nil {
			return "", err
		}
	}
	// WHY: past the bound the owner is unknown, not absent — the caller skips
	// unknown owners, so unrelated history survives.
	return "", nil
}

func recordCWD(line []byte) string {
	var h struct {
		CWD string `json:"cwd"`
	}
	if json.Unmarshal(line, &h) != nil {
		return ""
	}
	return h.CWD
}

// SessionRecord returns one record. An oversized record drains and reports
// oversized=true once with a bounded prefix for billing classification. Owner
// scans ignore the prefix: an oversized header proves nothing about ownership.
func SessionRecord(r *bufio.Reader) (line []byte, oversized bool, prefix []byte, err error) {
	for {
		part, rerr := r.ReadSlice('\n')
		if !oversized {
			if len(line)+len(part) > MaxSessionHeader {
				prefix = append(prefix, line...)
				prefix = append(prefix, part...)
				if len(prefix) > MaxSessionPrefix {
					prefix = prefix[:MaxSessionPrefix]
				}
				oversized, line = true, nil
			} else {
				line = append(line, part...)
			}
		} else if len(prefix) < MaxSessionPrefix {
			keep := min(len(part), MaxSessionPrefix-len(prefix))
			prefix = append(prefix, part[:keep]...)
		}
		if rerr != bufio.ErrBufferFull {
			return line, oversized, prefix, rerr
		}
	}
}

// TailLossError marks a truncated final record: the parse kept the completed
// records before the cut, and only the tail is lost. It unwraps to
// io.ErrUnexpectedEOF so callers can tell record-level loss from a whole-session
// open failure with errors.Is.
type TailLossError struct{}

func (TailLossError) Error() string { return "session ends mid-record; completed records kept" }
func (TailLossError) Unwrap() error { return io.ErrUnexpectedEOF }

// SessionRecordErr maps an unterminated final record to the tail-loss sentinel:
// a killed writer leaves bytes without the JSONL newline; the parse keeps the
// completed records and reports the tail as a record-level loss, so the lost
// turn can never read as a complete total.
func SessionRecordErr(line []byte, oversized bool, err error) error {
	if err == io.EOF && (len(line) > 0 || oversized) {
		return TailLossError{}
	}
	return err
}
