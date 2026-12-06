package migration

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

const (
	mib         = 1 << 20
	copyWorkers = 32
)

type copier struct {
	ctx      context.Context
	reflink  bool
	progress func(int64)
	onFile   func()
	bytes    atomic.Int64
	files    atomic.Int64
}

type copyJob struct {
	src, dst string
	info     fs.FileInfo
}

// tree copies src's contents into dst, which exists, fsyncing every file and
// directory before it returns (F2), each fsync a bump of progress. Files are
// copied and fsynced by a pool: a filesystem batches concurrent fsyncs into
// one log commit, where one at a time each pays its own. Modes and mtimes are
// kept, so F3 can tell what the steps wrote.
func (c *copier) tree(src, dst string) error {
	ctx, cancel := context.WithCancelCause(c.ctx)
	defer cancel(nil)
	jobs := make(chan copyJob)
	var wg sync.WaitGroup
	for range copyWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, mib)
			for j := range jobs {
				if ctx.Err() != nil {
					continue
				}
				if err := c.job(j, buf); err != nil {
					cancel(err)
				}
			}
		}()
	}
	var dirs []copyJob
	err := c.walk(ctx, src, dst, jobs, &dirs)
	close(jobs)
	wg.Wait()
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return cause
	}
	if err != nil {
		return err
	}
	if err := c.ctx.Err(); err != nil {
		return err
	}
	return c.syncDirs(dirs)
}

func (c *copier) walk(ctx context.Context, src, dst string, jobs chan<- copyJob, dirs *[]copyJob) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		s, d := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		info, err := e.Info()
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			if err := os.Mkdir(d, info.Mode().Perm()); err != nil {
				return err
			}
			*dirs = append(*dirs, copyJob{src: s, dst: d, info: info})
			if err := c.walk(ctx, s, d, jobs, dirs); err != nil {
				return err
			}
		case info.Mode()&fs.ModeSymlink != 0:
			to, err := os.Readlink(s)
			if err != nil {
				return err
			}
			if err := os.Symlink(to, d); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			select {
			case jobs <- copyJob{src: s, dst: d, info: info}:
			case <-ctx.Done():
				return ctx.Err()
			}
		default:
			return fmt.Errorf("%s: cannot copy a %s", s, info.Mode().Type())
		}
	}
	return nil
}

// syncDirs stamps each directory's mtime once nothing more is created in
// it, then fsyncs it, deepest first.
func (c *copier) syncDirs(dirs []copyJob) error {
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		if err := os.Chtimes(d.dst, d.info.ModTime(), d.info.ModTime()); err != nil {
			return err
		}
	}
	work := make(chan string)
	var wg sync.WaitGroup
	var first error
	var mu sync.Mutex
	for range copyWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for dir := range work {
				if err := syncDir(dir); err != nil {
					mu.Lock()
					first = cmp.Or(first, err)
					mu.Unlock()
					continue
				}
				c.progress(1)
			}
		}()
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		work <- dirs[i].dst
	}
	close(work)
	wg.Wait()
	return first
}

func (c *copier) job(j copyJob, buf []byte) error {
	in, err := os.Open(j.src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(j.dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, j.info.Mode().Perm())
	if err != nil {
		return err
	}
	if err := c.fill(in, out, j.info.Size(), buf); err != nil {
		out.Close()
		return err
	}
	if err := os.Chtimes(j.dst, j.info.ModTime(), j.info.ModTime()); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	c.files.Add(1)
	c.progress(1)
	if c.onFile != nil {
		c.onFile()
	}
	return out.Close()
}

func (c *copier) fill(in, out *os.File, size int64, buf []byte) error {
	if c.reflink {
		err := cloneFile(out, in)
		if err == nil {
			c.bytes.Add(size)
			c.progress(max(size/mib, 1))
			return nil
		}
		if !errors.Is(err, errNoClone) {
			return err
		}
	}
	for {
		n, err := in.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
			c.bytes.Add(int64(n))
			c.progress(1)
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

type tally struct {
	bytes int64
	files int64
	top   map[string]int64
}

func measure(ctx context.Context, root string, progress func(int64)) (tally, error) {
	t := tally{top: map[string]int64{}}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		top, _, _ := cutPath(rel)
		t.bytes += info.Size()
		t.files++
		t.top[top] += info.Size()
		progress(1)
		return nil
	})
	return t, err
}

func cutPath(rel string) (string, string, bool) {
	for i := 0; i < len(rel); i++ {
		if os.IsPathSeparator(rel[i]) {
			return rel[:i], rel[i+1:], true
		}
	}
	return rel, "", false
}

// syncWritten is F3: fsync what changed after since, files and directories.
func syncWritten(root string, since time.Time, progress func(int64)) error {
	var dirs []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.ModTime().Before(since) {
			return nil
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		err = f.Sync()
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		progress(1)
		return err
	})
	if err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := syncDir(dirs[i]); err != nil {
			return err
		}
		progress(1)
	}
	return syncDir(root)
}

// removeTree empties and removes dir, bumping progress per entry, so a long
// removal before READY is never mistaken for a stall.
func removeTree(ctx context.Context, dir string, progress func(int64)) error {
	if ok, err := exists(dir); err != nil || !ok {
		return err
	}
	if destroySubvolume(dir) == nil {
		progress(1)
		return nil
	}
	return removeEntries(ctx, dir, progress)
}

func removeEntries(ctx context.Context, dir string, progress func(int64)) error {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			if err := removeEntries(ctx, p, progress); err != nil {
				return err
			}
			continue
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		progress(1)
	}
	if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	progress(1)
	return nil
}
