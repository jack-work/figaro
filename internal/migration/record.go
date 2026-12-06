package migration

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/jack-work/figaro/internal/store"
)

const recordVersion = 1

const (
	methodSnapshot = "snapshot"
	methodReflink  = "reflink"
	methodClone    = "clone"
	methodCopy     = "copy"

	swapExchange  = "exchange"
	swapSwap      = "swap"
	swapTwoRename = "two-rename"
)

// Record is $STATE/migration.json. W1 writes it with Committed 0 before
// arias.next exists; W2 sets Committed after the swap, and that write is the
// commit point.
type Record struct {
	V         int         `json:"v"`
	ID        string      `json:"id"`
	Revision  string      `json:"revision"`
	Release   string      `json:"release"`
	Started   int64       `json:"started"`
	Method    string      `json:"method"`
	Swap      string      `json:"swap"`
	From      store.Shape `json:"from"`
	To        store.Shape `json:"to"`
	Steps     []string    `json:"steps"`
	Committed int64       `json:"committed"`
}

var ErrFutureRecord = errors.New("migration record written by a newer build")

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func readRecord(path string) (*Record, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if r.V > recordVersion {
		return &r, fmt.Errorf("%s is v%d, this build knows v%d: %w", path, r.V, recordVersion, ErrFutureRecord)
	}
	return &r, nil
}

func writeRecord(path string, r Record) error {
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return writeDurable(path, append(raw, '\n'))
}

// InProgress reads the intent record only, for a client waiting on a start.
func InProgress(state string) (started time.Time, ok bool) {
	r, err := readRecord(dirs{state}.record())
	if r == nil || (err != nil && !errors.Is(err, ErrFutureRecord)) {
		return time.Time{}, false
	}
	return time.UnixMilli(r.Started), true
}
