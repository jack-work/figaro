package migration

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const mib = 1 << 20

type copier struct {
	ctx      context.Context
	reflink  bool
	progress func(int64)
	onFile   func()
	buf      []byte
	bytes    int64
	files    int64
}

// tree copies src's contents into dst, which exists, fsyncing each file and
// each directory as it completes (F2). Modes and mtimes are kept, so F3 can
// tell what the steps wrote.
func (c *copier) tree(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := c.ctx.Err(); err != nil {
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
			if err := c.tree(s, d); err != nil {
				return err
			}
			if err := os.Chtimes(d, info.ModTime(), info.ModTime()); err != nil {
				return err
			}
			if err := syncDir(d); err != nil {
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
			if err := c.file(s, d, info); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s: cannot copy a %s", s, info.Mode().Type())
		}
		c.progress(1)
	}
	return nil
}

func (c *copier) file(src, dst string, info fs.FileInfo) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	if err := c.fill(in, out, info.Size()); err != nil {
		out.Close()
		return err
	}
	if err := os.Chtimes(dst, info.ModTime(), info.ModTime()); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	c.files++
	if c.onFile != nil {
		c.onFile()
	}
	return out.Close()
}

func (c *copier) fill(in, out *os.File, size int64) error {
	if c.reflink {
		err := cloneFile(out, in)
		if err == nil {
			c.bytes += size
			c.progress(max(size/mib, 1))
			return nil
		}
		if !errors.Is(err, errNoClone) {
			return err
		}
	}
	if c.buf == nil {
		c.buf = make([]byte, mib)
	}
	for {
		n, err := in.Read(c.buf)
		if n > 0 {
			if _, werr := out.Write(c.buf[:n]); werr != nil {
				return werr
			}
			c.bytes += int64(n)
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
