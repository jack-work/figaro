package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"text/tabwriter"

	"github.com/jack-work/figaro/figwal/xwal"
	"github.com/jack-work/figaro/internal/boot"
)

func main() {
	apply := flag.Bool("apply", false, "write .fork base=1 in every channel listed")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: stamped-forks [--apply] [store]\n\nLists the channels whose .fork carries an inherited base above 1 over an\nown log starting at 1: the shape every open refuses with ErrAbsorbConflict.\nWrites nothing without --apply. A daemon holding the store is stopped first\nand left down; the next call starts it. The store defaults to this figaro's.")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() > 1 {
		flag.Usage()
		os.Exit(2)
	}
	root := boot.AriaRoot()
	if flag.NArg() == 1 {
		root = flag.Arg(0)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	held, err := boot.HoldStoreForMaintenance(ctx, root, "stamped-forks", os.Stderr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "stamped-forks: %v\n", err)
		os.Exit(1)
	}
	found, err := xwal.StampedOwnLogs(root, *apply)
	held.Close()
	if len(found) > 0 {
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "NODE\tCHANNEL\t.FORK BASE\t.NODE BASE\tSEGMENTS\tWRITTEN")
		for _, s := range found {
			written := "-"
			if s.Fixed {
				written = "base=1"
			}
			fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%d\t%s\n", s.Node, s.Channel, s.Base, s.Recorded, s.Segments, written)
		}
		w.Flush()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "stamped-forks: %v\n", err)
		os.Exit(1)
	}
	switch {
	case *apply:
		fmt.Printf("%d channels in %s now read their own log (base=1)\n", len(found), root)
	case len(found) > 0:
		fmt.Printf("%d channels in %s; dry run, --apply writes base=1\n", len(found), root)
	default:
		fmt.Printf("no stamped own logs in %s\n", root)
	}
}
