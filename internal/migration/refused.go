package migration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

const (
	KindStep  = "step"
	KindSpace = "space"
)

// Refused is $STATE/refused.json, written only by the runner. A step
// refusal holds while the build and the store's sidecar are unchanged; a
// space refusal holds while the disk is short of Need.
type Refused struct {
	V           int    `json:"v"`
	Kind        string `json:"kind"`
	Revision    string `json:"revision"`
	Fingerprint string `json:"fingerprint"`
	Step        string `json:"step,omitempty"`
	Reason      string `json:"reason"`
	Need        int64  `json:"need,omitempty"`
	At          int64  `json:"at"`
}

// Refusal is the error a start that must not serve returns; the daemon
// answers every queued call with it and exits 78.
type Refusal struct {
	Kind   string
	Reason string
	Clear  string
	Err    error
	future bool
}

func (r *Refusal) Error() string {
	if r.future {
		return "the store is not this build's to open: " + r.Reason
	}
	msg := "the store was not migrated: " + r.Reason
	if r.Clear != "" {
		msg += "; " + r.Clear
	}
	return msg + "; the previous figaro opens the store as it left it"
}

func (r *Refusal) Unwrap() error { return r.Err }

func fingerprint(live string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(live, "schema.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return "none", nil
	}
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func readRefused(path string) (*Refused, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Refused
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, nil
	}
	return &r, nil
}

func clearText(path string) string {
	return "after fixing the cause, rm " + path + " lets the next start try again"
}

// classify sorts a failure before the commit. Only an error a step raised
// with no errno and no cancellation is deterministic; ENOSPC and EDQUOT are
// space; everything else (EIO, EROFS, EMFILE, ENOMEM, a signal) retries.
func classify(err error, inSteps bool) string {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ""
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		if errno == syscall.ENOSPC || isEDQUOT(errno) {
			return KindSpace
		}
		return ""
	}
	if inSteps {
		return KindStep
	}
	return ""
}

func spaceReason(state string, need, free int64, prev bool) string {
	msg := fmt.Sprintf("the copy needs %s free in %s and there is %s", human(need), state, human(free))
	if prev {
		msg += "; removing " + filepath.Join(state, prevName) + " frees the store kept from the last migration (the way back through it goes with it)"
	}
	return msg
}

func human(n int64) string {
	const gib = 1 << 30
	if n >= gib {
		return fmt.Sprintf("%.1f GiB", float64(n)/gib)
	}
	return fmt.Sprintf("%.1f MiB", float64(n)/mib)
}

func jsonIndent(v any) ([]byte, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	return append(raw, '\n'), err
}
