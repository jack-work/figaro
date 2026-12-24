package store

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestABoundFormThatCannotBeReadIsNamedAtTheFirstPass(t *testing.T) {
	dir := t.TempDir()
	be, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	w := newWatchers(t, be, 1)[0]
	corruptBoundForm(t, dir, be, w)
	if be, err = NewXwalBackend(dir, 0); err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	var said bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&said, nil)))
	defer slog.SetDefault(before)
	be.ReconcileStudyIndex()
	for _, line := range strings.Split(said.String(), "\n") {
		if strings.Contains(line, "bound forms cannot be read") && strings.Contains(line, w) && strings.Contains(line, "without telling them") {
			return
		}
	}
	t.Fatalf("the pass does not name %s and what follows:\n%s", w, said.String())
}
