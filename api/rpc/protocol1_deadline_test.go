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
		"0.105.0 deletes api/rpc/protocol1.go and its seams (the hello-first call in sdk, the hello read in angelus serveRequests, the passage widening in "+
		"PassageProtocolError, the hello-less default in angelus.handleConn, status protocols); remove them, or move "+
		"Protocol1RemovedBy only by Gluck's order", source.UTC().Format(time.DateOnly), Protocol1RemovedBy)
}

// protocol1Introduced is when this overlap was written. A source date
// before it is not this tree's: nixpkgs' stdenv exports 1980 by default.
var protocol1Introduced = time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

// sourceDate dates the tree being tested, never the wall clock alone, so a
// release rebuilt after the deadline still passes: SOURCE_DATE_EPOCH when it
// is this tree's (the flake's checks set the commit time), else the HEAD
// commit, else now. It stats the git log of HEAD so a new commit is a new
// test input to the go test cache.
func sourceDate(t *testing.T) time.Time {
	t.Helper()
	return sourceDateFrom(t, os.Getenv("SOURCE_DATE_EPOCH"), headCommitTime, time.Now())
}

func headCommitTime() (time.Time, bool) {
	if out, err := exec.Command("git", "rev-parse", "--git-path", "logs/HEAD").Output(); err == nil {
		_, _ = os.Stat(strings.TrimSpace(string(out)))
	}
	out, err := exec.Command("git", "log", "-1", "--format=%ct", "HEAD").Output()
	if err != nil {
		return time.Time{}, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(n, 0), true
}

func sourceDateFrom(t *testing.T, epoch string, head func() (time.Time, bool), now time.Time) time.Time {
	t.Helper()
	var dated time.Time
	if epoch != "" {
		n, err := strconv.ParseInt(epoch, 10, 64)
		if err != nil {
			t.Fatalf("SOURCE_DATE_EPOCH %q: %v", epoch, err)
		}
		if at := time.Unix(n, 0); !at.Before(protocol1Introduced) {
			dated = at
		}
	}
	if at, ok := head(); ok && at.After(dated) {
		dated = at
	}
	if dated.IsZero() {
		return now
	}
	return dated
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
	commit := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	clock := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	withHead := func() (time.Time, bool) { return commit, true }
	noGit := func() (time.Time, bool) { return time.Time{}, false }
	for _, tc := range []struct {
		name  string
		epoch string
		head  func() (time.Time, bool)
		want  time.Time
	}{
		{"the flake's commit time", "1797375600", noGit, time.Unix(1797375600, 0)},
		{"an epoch inside the overlap loses to a later HEAD", "1797375600", withHead, commit},
		{"an epoch after HEAD wins", "1800000000", withHead, time.Unix(1800000000, 0)},
		{"stdenv's 1980 default counts as unset", "315532800", withHead, commit},
		{"any date before the overlap counts as unset", "1700000000", withHead, commit},
		{"unset, in a git tree", "", withHead, commit},
		{"unset, no git: the clock", "", noGit, clock},
		{"stdenv's default, no git: the clock", "315532800", noGit, clock},
	} {
		if got := sourceDateFrom(t, tc.epoch, tc.head, clock); !got.Equal(tc.want) {
			t.Fatalf("%s: dated %s, want %s", tc.name, got.UTC(), tc.want.UTC())
		}
	}
	if protocol1Overdue(deadline, sourceDateFrom(t, "1797375600", noGit, clock)) != nil {
		t.Fatal("the v0.104.0 tree, rebuilt by the flake on any later day, must pass")
	}
	if protocol1Overdue(deadline, sourceDateFrom(t, "315532800", noGit, clock)) == nil {
		t.Fatal("a dev shell's 1980 epoch hid an overdue overlap")
	}
}
