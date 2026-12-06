package migration

import (
	"errors"
	"os"
	"path/filepath"
)

var errNoExchange = errors.New("no atomic exchange here")

// probeSwap tries the platform's exchange on two scratch directories in
// state; a filesystem without it gets the three renames.
func probeSwap(state string) (string, error) {
	if nativeSwap == swapTwoRename {
		return swapTwoRename, nil
	}
	a, err := os.MkdirTemp(state, ".swap-probe-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(a)
	b, err := os.MkdirTemp(state, ".swap-probe-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(b)
	switch err := exchange(a, b); {
	case err == nil:
		return nativeSwap, nil
	case errors.Is(err, errNoExchange):
		return swapTwoRename, nil
	default:
		return "", err
	}
}

// swapIn puts next at live and live at next. The two-rename fallback passes
// through a moment with no live directory; recovery reads that state back.
func swapIn(d dirs, method string, at func(string)) error {
	if method != swapTwoRename {
		if err := exchange(d.next(), d.live()); err != nil {
			return err
		}
		return syncDir(d.state)
	}
	steps := []struct{ from, to, point string }{
		{d.live(), d.swap(), "swap-1"},
		{d.next(), d.live(), "swap-2"},
		{d.swap(), d.next(), ""},
	}
	for _, s := range steps {
		if err := os.Rename(s.from, s.to); err != nil {
			return err
		}
		if err := syncDir(filepath.Dir(s.to)); err != nil {
			return err
		}
		if s.point != "" {
			at(s.point)
		}
	}
	return nil
}
