package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/store"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: ariasseed <stopped store dir> <reaped conversations to add>")
		os.Exit(2)
	}
	n, err := strconv.Atoi(os.Args[2])
	if err != nil || n < 0 {
		fmt.Fprintf(os.Stderr, "ariasseed: %q is not a count\n", os.Args[2])
		os.Exit(2)
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := seed(os.Args[1], n); err != nil {
		fmt.Fprintln(os.Stderr, "ariasseed:", err)
		os.Exit(1)
	}
}

func seed(dir string, n int) error {
	b, err := store.NewXwalBackend(dir, 0)
	if err != nil {
		return err
	}
	outfit, err := b.CreateOutfit("ariasseed", form.Build(form.Snapshot{}, map[string]json.RawMessage{
		"system.provider": json.RawMessage(`"ariasseed"`),
		"system.model":    json.RawMessage(`"ariasseed"`),
	}, nil))
	if err != nil {
		return err
	}
	reaped, _ := json.Marshal("ariasseed")
	for range n {
		id, err := b.CreateConversation(outfit, store.MintedBy("user:0"))
		if err != nil {
			return err
		}
		if _, err := b.ApplyFormPrivileged(id, form.Build(form.Snapshot{}, map[string]json.RawMessage{store.ReapedKey: reaped}, nil)); err != nil {
			return err
		}
	}
	return b.Close()
}
