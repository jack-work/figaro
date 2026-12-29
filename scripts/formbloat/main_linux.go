package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/store"
)

func main() {
	forms := flag.Int("forms", 1, "seed: forms to make")
	versions := flag.Int("versions", 56000, "seed: versions of each form")
	bigEvery := flag.Int("big-every", 100, "seed: one version in N rewrites the big key")
	bigKB := flag.Int("big-kb", 200, "seed: size of the big key")
	entries := flag.Int("entries", 300, "seed: live queue entries")
	studiers := flag.Int("studiers", 3, "seed: figaros that study the form, spread over its life")
	readEvery := flag.Int("read-every", 500, "seed: a studier is shown the form every N versions")
	segmentMB := flag.Int("segment-mb", 8, "segment size")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: formbloat [flags] seed|size|open|drop|merge <store dir>")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 2 {
		flag.Usage()
		os.Exit(2)
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	dir := flag.Arg(1)
	segment := *segmentMB << 20
	var err error
	switch flag.Arg(0) {
	case "seed":
		s := seeder{versions: *versions, bigEvery: *bigEvery, bigBytes: *bigKB << 10, entries: *entries, studiers: *studiers, readEvery: *readEvery}
		err = s.seed(dir, segment, *forms)
	case "size":
		err = printSize(dir)
	case "open":
		err = measureOpen(dir, segment)
	case "drop", "merge":
		err = runPass(dir, segment, flag.Arg(0))
	default:
		flag.Usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "formbloat:", err)
		os.Exit(1)
	}
}

type seeder struct {
	versions, bigEvery, bigBytes, entries, studiers, readEvery int
}

func (s seeder) seed(dir string, segment, forms int) error {
	b, err := store.NewXwalBackend(dir, segment)
	if err != nil {
		return err
	}
	b.SetStudyFolder(func(string, arialog.Log[message.Message], arialog.Entry[message.Message]) error { return nil })
	for i := range forms {
		if err := s.form(b, rand.New(rand.NewPCG(uint64(i), 1))); err != nil {
			return errors.Join(err, b.Close())
		}
	}
	return b.Close()
}

type studier struct {
	id  string
	log arialog.Log[message.Message]
}

func (s seeder) form(b *store.XwalBackend, r *rand.Rand) error {
	id, _, err := b.CreateForm("", set("role", "queue"))
	if err != nil {
		return err
	}
	src, err := b.Studied(id)
	if err != nil {
		return err
	}
	snap := src.State()
	var watching []studier
	for v := range s.versions {
		if len(watching) < s.studiers && v == s.versions*len(watching)/s.studiers {
			w, err := study(b, id)
			if err != nil {
				return err
			}
			watching = append(watching, w)
		}
		if v%s.readEvery == 0 {
			for _, w := range watching {
				if err := show(b, w, id); err != nil {
					return err
				}
			}
		}
		p := s.patch(snap, r, v)
		snap = snap.Apply(p)
		if _, err := b.ApplyForm(id, p); err != nil {
			return err
		}
	}
	return nil
}

func set(k, v string) form.Patch {
	raw, _ := json.Marshal(v)
	return form.Build(form.Snapshot{}, map[string]json.RawMessage{k: raw}, nil)
}

func study(b *store.XwalBackend, id string) (studier, error) {
	aria, _, err := b.ForkWith("", 0, set("mantra", "reads the queue"))
	if err != nil {
		return studier{}, err
	}
	decl, err := b.StudyForm(aria, id, nil)
	if err != nil {
		return studier{}, err
	}
	b.SetObservedForms(aria, decl.Studies)
	log, err := b.OpenFigIR(aria)
	return studier{aria, log}, err
}

func show(b *store.XwalBackend, w studier, id string) error {
	e, err := w.log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleOutput}})
	if err != nil {
		return err
	}
	return b.PutStudyRow(w.id, e.LT, json.RawMessage(`{}`))
}

func (s seeder) patch(snap form.Snapshot, r *rand.Rand, v int) form.Patch {
	if v%s.bigEvery == 0 {
		return form.Build(snap, map[string]json.RawMessage{"beat.critics.0": text(r, s.bigBytes)}, nil)
	}
	entry := fmt.Sprintf("queue.t%05d", v%s.entries)
	if v/s.entries%4 == 0 {
		return form.Build(snap, map[string]json.RawMessage{
			entry: json.RawMessage(fmt.Sprintf(`{"state":"ready","title":%s,"priority":%d,"attempts":0}`, text(r, 120), v%5)),
		}, nil)
	}
	return form.Build(snap, map[string]json.RawMessage{
		entry + ".state":    json.RawMessage(fmt.Sprintf(`"s%d"`, v/s.entries%4)),
		entry + ".state_at": json.RawMessage(fmt.Sprintf(`%d`, 1700000000+v)),
	}, nil)
}

func text(r *rand.Rand, n int) json.RawMessage {
	var b strings.Builder
	for b.Len() < n {
		fmt.Fprintf(&b, "%x ", r.Uint64())
	}
	raw, _ := json.Marshal(b.String()[:n])
	return raw
}

func sizes(dir string) (forms, all int64, segments int, err error) {
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		all += info.Size()
		if rel, _ := filepath.Rel(dir, path); strings.HasPrefix(rel, "form"+string(filepath.Separator)) {
			forms += info.Size()
			if strings.HasSuffix(path, ".jsonl") {
				segments++
			}
		}
		return nil
	})
	return forms, all, segments, err
}

func printSize(dir string) error {
	forms, all, segments, err := sizes(dir)
	fmt.Printf("form channel %.1f MB in %d segments, store %.1f MB\n", mb(forms), segments, mb(all))
	return err
}

func mb(n int64) float64 { return float64(n) / 1e6 }

func evict(dir string) error {
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		return dropPages(path)
	})
}

func dropPages(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Sync(); err != nil {
		return err
	}
	return unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED)
}

func formIDs(b *store.XwalBackend) []string {
	var ids []string
	for _, n := range b.Forms() {
		ids = append(ids, n.ID)
	}
	return ids
}

func measureOpen(dir string, segment int) error {
	if err := evict(dir); err != nil {
		return err
	}
	start := time.Now()
	b, err := store.NewXwalBackend(dir, segment)
	if err != nil {
		return err
	}
	defer b.Close()
	opened := time.Since(start)
	ids := formIDs(b)
	start = time.Now()
	for _, id := range ids {
		if _, err := b.FormAt(id); err != nil {
			return err
		}
	}
	fmt.Printf("cold pages: store open %v, first read of %d forms %v\n", opened.Round(time.Millisecond), len(ids), time.Since(start).Round(time.Millisecond))
	return nil
}

func runPass(dir string, segment int, pass string) error {
	b, err := store.NewXwalBackend(dir, segment)
	if err != nil {
		return err
	}
	defer b.Close()
	b.ReconcileStudyIndex()
	want := map[string]string{}
	for _, id := range formIDs(b) {
		if want[id], err = headOf(b, id); err != nil {
			return err
		}
	}
	runtime.GC()
	cpu, start := cpuTime(), time.Now()
	if pass == "drop" {
		_, err = b.RetainForms(context.Background(), false, 0)
	} else {
		_, err = b.MergeForms(context.Background(), false, 0)
	}
	fmt.Printf("%s pass: %v, cpu %v, peak rss %d MB\n", pass, time.Since(start).Round(time.Millisecond), (cpuTime() - cpu).Round(time.Millisecond), peakRSS())
	if err != nil {
		return err
	}
	for id, was := range want {
		now, err := headOf(b, id)
		if err != nil || now != was {
			return errors.Join(fmt.Errorf("%s: the head is another after the pass", id), err)
		}
	}
	return nil
}

func headOf(b *store.XwalBackend, id string) (string, error) {
	at, err := b.FormAt(id)
	if err != nil {
		return "", err
	}
	raw, err := at.Snapshot.MarshalJSON()
	return fmt.Sprintf("%d %s", at.Version, raw), err
}

func cpuTime() time.Duration {
	var u syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &u)
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

func peakRSS() int64 {
	var u syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &u)
	return int64(u.Maxrss) / 1024
}
