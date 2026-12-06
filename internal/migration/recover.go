package migration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// recoverAttempt is step 1: it reads the record and leaves either no
// attempt or, after a commit, the finished cleanup.
func recoverAttempt(d dirs, now func() time.Time, at func(string), progress func(int64)) error {
	if now == nil {
		now = time.Now
	}
	rec, err := readRecord(d.record())
	if err != nil {
		return err
	}
	if rec == nil {
		return removeStrays(d, progress)
	}
	if rec.Committed != 0 {
		return finish(d, rec, now, at)
	}
	return undo(d, rec, progress)
}

func removeStrays(d dirs, progress func(int64)) error {
	live, err := exists(d.live())
	if err != nil {
		return err
	}
	if !live {
		swap, err := exists(d.swap())
		if err != nil {
			return err
		}
		if swap {
			if err := os.Rename(d.swap(), d.live()); err != nil {
				return err
			}
			if err := syncDir(d.state); err != nil {
				return err
			}
		} else if next, err := exists(d.next()); err != nil || next {
			return errors.Join(err, fmt.Errorf("%s is missing and %s is there with no migration record; refusing to guess which store to keep", d.live(), d.next()))
		}
	}
	for _, p := range []string{d.record() + ".tmp", d.refused() + ".tmp"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	for _, p := range []string{d.next(), d.swap()} {
		if err := removeTree(context.Background(), p, progress); err != nil {
			return err
		}
	}
	return syncDir(d.state)
}

// undo finds the old store by the id it lacks, puts it at arias, and removes
// whatever carries the id. Every state it passes through is one it reads back.
func undo(d dirs, rec *Record, progress func(int64)) error {
	has := func(p string) bool { return idOf(p) == rec.ID }
	live, err := exists(d.live())
	if err != nil {
		return err
	}
	if !live || has(d.live()) {
		old := ""
		for _, p := range []string{d.next(), d.swap()} {
			ok, err := exists(p)
			if err != nil {
				return err
			}
			if !ok || has(p) {
				continue
			}
			if old != "" {
				return fmt.Errorf("migration %s: both %s and %s lack its id; refusing to choose the old store", rec.ID, nextName, swapName)
			}
			old = p
		}
		if old == "" {
			return fmt.Errorf("migration %s: no store without its id beside %s; refusing to touch it", rec.ID, d.live())
		}
		if err := putBack(d, rec, old, live); err != nil {
			return err
		}
	}
	for _, p := range []string{d.next(), d.swap()} {
		if err := removeTree(context.Background(), p, progress); err != nil {
			return err
		}
	}
	if err := syncDir(d.state); err != nil {
		return err
	}
	return removeDurable(d.record())
}

func putBack(d dirs, rec *Record, old string, live bool) error {
	if live && old == d.next() && rec.Swap != swapTwoRename {
		err := exchange(d.next(), d.live())
		if err == nil {
			return syncDir(d.state)
		}
		if !errors.Is(err, errNoExchange) {
			return err
		}
	}
	if live {
		aside := ""
		for _, p := range []string{d.next(), d.swap()} {
			if ok, err := exists(p); err != nil {
				return err
			} else if !ok {
				aside = p
				break
			}
		}
		if aside == "" {
			return fmt.Errorf("migration %s: no free name to move the uncommitted %s aside", rec.ID, d.live())
		}
		if err := os.Rename(d.live(), aside); err != nil {
			return err
		}
		if err := syncDir(d.state); err != nil {
			return err
		}
	}
	if err := os.Rename(old, d.live()); err != nil {
		return err
	}
	return syncDir(d.state)
}

// finish is F6. Each step checks before it acts, so a crash anywhere in it
// is finished by the next start.
func finish(d dirs, rec *Record, now func() time.Time, at func(string)) error {
	next, err := exists(d.next())
	if err != nil {
		return err
	}
	if next {
		prev, err := exists(d.prev())
		if err != nil {
			return err
		}
		if prev {
			if err := retire(d, now()); err != nil {
				return err
			}
			at("prev-dropped")
		}
		if err := os.Rename(d.next(), d.prev()); err != nil {
			return err
		}
		if err := syncDir(d.state); err != nil {
			return err
		}
		at("prev-moved")
	}
	if err := stampRetired(d, now()); err != nil {
		return err
	}
	at("retired")
	if err := removeDurable(filepath.Join(d.live(), idName)); err != nil {
		return err
	}
	at("id-removed")
	if err := syncDir(d.state); err != nil {
		return err
	}
	return removeDurable(d.record())
}

// retire moves arias.prev to a drop name; the pruner removes drops after
// READY, so no removal of a whole store runs before it.
func retire(d dirs, now time.Time) error {
	name := dropPrefix + strconv.FormatInt(now.UnixMilli(), 10)
	for i := 1; ; i++ {
		ok, err := exists(filepath.Join(d.state, name))
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		name = fmt.Sprintf("%s%d-%d", dropPrefix, now.UnixMilli(), i)
	}
	if err := os.Rename(d.prev(), filepath.Join(d.state, name)); err != nil {
		return err
	}
	return syncDir(d.state)
}

func retiredAt(prev string) (time.Time, bool) {
	raw, err := os.ReadFile(filepath.Join(prev, retiredName))
	if err != nil {
		return time.Time{}, false
	}
	ms, err := strconv.ParseInt(string(bytes.TrimSpace(raw)), 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.UnixMilli(ms), true
}

func stampRetired(d dirs, now time.Time) error {
	if ok, err := exists(d.prev()); err != nil || !ok {
		return err
	}
	if _, ok := retiredAt(d.prev()); ok {
		return nil
	}
	return writeDurable(filepath.Join(d.prev(), retiredName), []byte(strconv.FormatInt(now.UnixMilli(), 10)+"\n"))
}
