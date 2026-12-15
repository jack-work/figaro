package rpc

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func protocol1Deadline(t *testing.T) time.Time {
	t.Helper()
	d, err := time.Parse(time.DateOnly, Protocol1RemovedBy)
	if err != nil {
		t.Fatalf("Protocol1RemovedBy %q: %v", Protocol1RemovedBy, err)
	}
	return d.AddDate(0, 0, 1)
}

func protocol1Overdue(deadline, source time.Time) error {
	if source.Before(deadline) {
		return nil
	}
	return fmt.Errorf("this source is dated %s, after %s: protocol 1 is still accepted. "+
		"0.105.0 deletes api/rpc/protocol1.go and its seams (the hello-first call in sdk, the passage widening in "+
		"PassageProtocolError, the hello-less default in angelus.handleConn, status protocols); remove them, or move "+
		"Protocol1RemovedBy only by Gluck's order", source.UTC().Format(time.DateOnly), Protocol1RemovedBy)
}

// sourceDate dates the tree being tested, never the wall clock alone, so a
// release rebuilt after the deadline still passes: SOURCE_DATE_EPOCH (the
// flake sets it to the commit's time), else the HEAD commit, else now.
func sourceDate(t *testing.T) time.Time {
	t.Helper()
	if s := os.Getenv("SOURCE_DATE_EPOCH"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			t.Fatalf("SOURCE_DATE_EPOCH %q: %v", s, err)
		}
		return time.Unix(n, 0)
	}
	if out, err := exec.Command("git", "log", "-1", "--format=%ct", "HEAD").Output(); err == nil {
		if n, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); err == nil {
			return time.Unix(n, 0)
		}
	}
	return time.Now()
}

func TestProtocol1IsGoneByItsDeadline(t *testing.T) {
	if err := protocol1Overdue(protocol1Deadline(t), sourceDate(t)); err != nil {
		t.Fatal(err)
	}
}

func TestTheProtocol1DeadlineDatesTheSource(t *testing.T) {
	deadline := protocol1Deadline(t)
	for _, tc := range []struct {
		name  string
		at    string
		fails bool
	}{
		{"the day 0.104.0 is cut", "2026-12-15T23:00:00Z", false},
		{"the last day", "2027-01-15T23:59:59Z", false},
		{"the day after", "2027-01-16T00:00:00Z", true},
	} {
		at, err := time.Parse(time.RFC3339, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		err = protocol1Overdue(deadline, at)
		if tc.fails != (err != nil) {
			t.Fatalf("%s: overdue = %v", tc.name, err)
		}
		if tc.fails && !strings.Contains(err.Error(), "0.105.0 deletes api/rpc/protocol1.go") {
			t.Fatalf("%s: the failure does not name the removal: %v", tc.name, err)
		}
	}
	t.Setenv("SOURCE_DATE_EPOCH", "1797375600")
	if got := sourceDate(t); !got.Equal(time.Unix(1797375600, 0)) {
		t.Fatalf("SOURCE_DATE_EPOCH not honoured: %s", got)
	}
	if protocol1Overdue(deadline, sourceDate(t)) != nil {
		t.Fatal("a tree dated 2026-12-15, the 0.104.0 cut, rebuilt on any later day must pass")
	}
}
