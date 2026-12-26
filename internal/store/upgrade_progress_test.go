package store

import (
	"testing"

	"github.com/jack-work/figaro/internal/progress"
)

func TestTheForkWatermarkStepCountsEveryFork(t *testing.T) {
	dir := t.TempDir()
	b, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	conv := newWatchers(t, b, 1)[0]
	turn(t, b, conv, 2)
	const forks = 16
	for range forks {
		if _, _, err := b.Fork(conv); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	schema, err := readSchema(dir)
	if err != nil {
		t.Fatal(err)
	}
	schema.Inherited = false
	if err := writeSchema(dir, schema); err != nil {
		t.Fatal(err)
	}
	b, err = openXwalBackend(dir, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })

	_, before := progress.Sample()
	if err := b.inheritForkWatermarksAtOpen(); err != nil {
		t.Fatal(err)
	}
	stage, after := progress.Sample()
	if stage != "opening the store: fork watermarks" || after-before < forks {
		t.Fatalf("the step over %d forks ran as %q and counted %d", forks, stage, after-before)
	}
}
