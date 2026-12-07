package outfit_test

import (
	"encoding/json"
	"fmt"
	"github.com/jack-work/figaro/api/form"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/internal/outfit"
)

func TestCacheSeesAnEditedOutfit(t *testing.T) {
	dir := t.TempDir()
	writeOutfit(t, dir, "base", "[system]\nmodel = \"first\"\n")
	writeOutfit(t, dir, "top", "layers = [\"base\"]\n")
	o := outfit.New(dir)
	// Zero window: check the disk on every ask.
	o.SetStaleWindow(0)

	patch, err := o.Load("top")
	require.NoError(t, err)
	require.Equal(t, `"first"`, string(mustEntry(patch, "system.model")))

	// Rewritten with a different size, so mtime granularity cannot mask it.
	writeOutfit(t, dir, "base", "[system]\nmodel = \"second-and-longer\"\n")
	patch, err = o.Load("top")
	require.NoError(t, err)
	assert.Equal(t, `"second-and-longer"`, string(mustEntry(patch, "system.model")),
		"an edit to a LAYER must invalidate the outfit above it")
}

func TestCacheSeesAnEditedContentFile(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "credo.md"), []byte("first"), 0o600))
	writeOutfit(t, dir, "top", "system = { credo = { fileName = \"credo.md\" } }\n")
	o := outfit.New(dir)
	o.SetStaleWindow(0)

	patch, err := o.Load("top")
	require.NoError(t, err)
	require.Contains(t, string(mustEntry(patch, "system.credo")), "first")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "credo.md"), []byte("second-and-longer"), 0o600))
	patch, err = o.Load("top")
	require.NoError(t, err)
	assert.Contains(t, string(mustEntry(patch, "system.credo")), "second-and-longer",
		"a fileName dependency must invalidate the outfit that names it")
}

func TestCacheSeesSkillsAddedAndRemoved(t *testing.T) {
	dir := t.TempDir()
	skills := filepath.Join(dir, "skills")
	require.NoError(t, os.MkdirAll(skills, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(skills, "alpha.md"), []byte("---\nname: alpha\n---\nbody\n"), 0o600))
	writeOutfit(t, dir, "top", "skills = { dirName = \"skills\" }\n")
	o := outfit.New(dir)
	o.SetStaleWindow(0)

	patch, err := o.Load("top")
	require.NoError(t, err)
	_, hasAlpha := patch.Entry("skills.alpha")
	require.True(t, hasAlpha)
	_, hasBeta := patch.Entry("skills.beta")
	require.False(t, hasBeta)

	// Same-tick changes are simulated by putting the directory's mtime back:
	// on a coarse clock most real adds look exactly like this.
	sameTick := func(change func()) {
		before, err := os.Stat(skills)
		require.NoError(t, err)
		change()
		require.NoError(t, os.Chtimes(skills, before.ModTime(), before.ModTime()))
	}

	sameTick(func() {
		require.NoError(t, os.WriteFile(filepath.Join(skills, "beta.md"), []byte("---\nname: beta\n---\nbody\n"), 0o600))
	})
	patch, err = o.Load("top")
	require.NoError(t, err)
	_, hasNew := patch.Entry("skills.beta")
	assert.True(t, hasNew, "an ADDED skill must invalidate the outfit")

	sameTick(func() { require.NoError(t, os.Remove(filepath.Join(skills, "alpha.md"))) })
	patch, err = o.Load("top")
	require.NoError(t, err)
	_, stillAlpha := patch.Entry("skills.alpha")
	assert.False(t, stillAlpha, "a REMOVED skill must invalidate the outfit")
}

// A same-size edit that keeps the mtime is invisible to stat; the racy rule
// must catch it by content (issue #37).
func TestCacheSeesASameSizeEditInTheSameTick(t *testing.T) {
	dir := t.TempDir()
	credo := filepath.Join(dir, "credo.md")
	require.NoError(t, os.WriteFile(credo, []byte("first"), 0o600))
	writeOutfit(t, dir, "top", "[system]\ncredo = { fileName = \"credo.md\" }\n")
	o := outfit.New(dir)
	o.SetStaleWindow(0)

	patch, err := o.Load("top")
	require.NoError(t, err)
	require.Contains(t, string(mustEntry(patch, "system.credo")), "first")

	before, err := os.Stat(credo)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(credo, []byte("again"), 0o600))
	require.NoError(t, os.Chtimes(credo, before.ModTime(), before.ModTime()))

	patch, err = o.Load("top")
	require.NoError(t, err)
	assert.Contains(t, string(mustEntry(patch, "system.credo")), "again",
		"an edit that changes neither size nor mtime must still invalidate a racy dep")
}

// A skill directory that settled long ago and then changes in place is seen
// through its mtime as before; the racy rule only adds checks, never removes one.
func TestCacheSeesAnOldDirectoryChange(t *testing.T) {
	dir := t.TempDir()
	skills := filepath.Join(dir, "skills")
	require.NoError(t, os.MkdirAll(skills, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(skills, "alpha.md"), []byte("---\nname: alpha\n---\nbody\n"), 0o600))
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(skills, old, old))
	writeOutfit(t, dir, "top", "skills = { dirName = \"skills\" }\n")
	o := outfit.New(dir)
	o.SetStaleWindow(0)

	_, err := o.Load("top")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(skills, "beta.md"), []byte("---\nname: beta\n---\nbody\n"), 0o600))
	patch, err := o.Load("top")
	require.NoError(t, err)
	_, hasBeta := patch.Entry("skills.beta")
	assert.True(t, hasBeta)
}

func TestCacheSeesALayerAppear(t *testing.T) {
	dir := t.TempDir()
	writeOutfit(t, dir, "top", "layers = [\"later\"]\n[system]\nmodel = \"own\"\n")
	o := outfit.New(dir)
	o.SetStaleWindow(0)

	_, err := o.Load("top")
	require.Error(t, err)

	writeOutfit(t, dir, "later", "[system]\ncredo = \"arrived\"\n")
	patch, err := o.Load("top")
	require.NoError(t, err)
	assert.Equal(t, `"arrived"`, string(mustEntry(patch, "system.credo")))
}

func bigConfig(t testing.TB, skillCount, skillBytes int) string {
	t.Helper()
	dir := t.TempDir()
	skills := filepath.Join(dir, "skills")
	require.NoError(t, os.MkdirAll(skills, 0o755))
	body := strings.Repeat("lorem ipsum dolor sit amet, consectetur adipiscing elit. ", skillBytes/56+1)
	for i := 0; i < skillCount; i++ {
		text := fmt.Sprintf("---\nname: skill-%02d\ndescription: one of many\n---\n%s", i, body)
		require.NoError(t, os.WriteFile(filepath.Join(skills, fmt.Sprintf("skill-%02d.md", i)), []byte(text), 0o600))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "credo.md"), []byte("---\nname: credo\n---\n"+body), 0o600))

	write := func(name, body string) {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "outfits"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "outfits", name+".toml"), []byte(body), 0o600))
	}
	write("house", "skills = { dirName = \"skills\" }\n[system]\ncache_control = \"5m\"\ncredo = { fileName = \"credo.md\" }\n")
	write("anthropic", "[system]\nprovider = \"anthropic\"\nmodel = \"claude-sonnet-4-5\"\nmax_tokens = 32000\n")
	write("terse", "layers = [\"house\"]\n[system]\nverbosity = \"low\"\n")
	write("thorough", "layers = [\"house\"]\n[system]\nthinking_effort = \"high\"\nthinking_budget = 8192\n")
	write("review", "layers = [\"terse\", \"thorough\"]\n[system]\ntemperature = 0.2\n")
	write("full", "layers = [\"anthropic\", \"review\"]\n[system]\nparallel_tool_calls = true\n")
	return dir
}

func BenchmarkFoldCold(b *testing.B) {
	dir := bigConfig(b, 40, 3000)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := outfit.New(dir).Load("full"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkFoldWarm(b *testing.B) {
	dir := bigConfig(b, 40, 3000)
	o := outfit.New(dir)
	if _, err := o.Load("full"); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := o.Load("full"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkFoldWarmEightArias(b *testing.B) {
	dir := bigConfig(b, 40, 3000)
	o := outfit.New(dir)
	if _, err := o.Load("full"); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for j := 0; j < 8; j++ {
			if _, err := o.Load("full"); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkResolveClosure(b *testing.B) {
	dir := bigConfig(b, 40, 3000)
	o := outfit.New(dir)
	o.Resolve("full")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if c := o.Resolve("full"); c == nil {
			b.Fatal("nil closure")
		}
	}
}

// Nothing sweeps on a timer: a stale entry drops when touched, or on the next insert.
func TestDeletedOutfitIsEvictedFromTheCache(t *testing.T) {
	dir := t.TempDir()
	writeOutfit(t, dir, "doomed", "[system]\nmodel = \"m\"\n")
	o := outfit.New(dir)
	o.SetStaleWindow(0)

	_, err := o.Load("doomed")
	require.NoError(t, err)
	require.Equal(t, 1, o.CachedFolds())

	require.NoError(t, os.Remove(filepath.Join(dir, "outfits", "doomed.toml")))
	_, err = o.LoadOptional("doomed")
	require.NoError(t, err, "a requested outfit that vanished is an absence, not a fault")
	assert.Equal(t, 0, o.CachedFolds(), "the entry for a deleted outfit must be dropped")
}

func TestCacheStaysUnderItsByteBudget(t *testing.T) {
	dir := t.TempDir()
	o := outfit.New(dir)
	o.SetStaleWindow(time.Hour) // one epoch: measure eviction, not invalidation
	const budget = 4096
	o.SetFoldBudget(budget)
	body := strings.Repeat("x", 512)
	for i := 0; i < 200; i++ {
		name := fmt.Sprintf("ephemeral-%03d", i)
		writeOutfit(t, dir, name, fmt.Sprintf("[system]\nmodel = \"%s\"\n", body))
		_, err := o.Load(name)
		require.NoError(t, err)
	}
	assert.LessOrEqual(t, o.CachedBytes(), budget, "the fold cache must stay under its budget")
	assert.Greater(t, o.CachedFolds(), 0, "and must not evict itself to nothing")
}

func mustEntry(p form.Patch, key string) json.RawMessage {
	e, ok := p.Entry(key)
	if !ok {
		return nil
	}
	return e.New
}

func TestCacheSeesARelinkedStoreFileOfTheSameSizeAndMtime(t *testing.T) {
	dir := t.TempDir()
	store := t.TempDir()
	stamp := time.Unix(1, 0)
	for gen, body := range map[string]string{"a": "[charter]\npurpose = \"v1\"\n", "b": "[charter]\npurpose = \"v2\"\n"} {
		path := filepath.Join(store, gen, "role.toml")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o444))
		require.NoError(t, os.Chtimes(path, stamp, stamp))
	}
	current := filepath.Join(t.TempDir(), "current")
	require.NoError(t, os.Symlink(filepath.Join(store, "a"), current))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "outfits"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(current, "role.toml"), filepath.Join(dir, "outfits", "role.toml")))
	o := outfit.New(dir)
	o.SetStaleWindow(0)

	patch, err := o.Load("role")
	require.NoError(t, err)
	require.Equal(t, `"v1"`, string(mustEntry(patch, "charter.purpose")))

	next := current + ".new"
	require.NoError(t, os.Symlink(filepath.Join(store, "b"), next))
	require.NoError(t, os.Rename(next, current))
	patch, err = o.Load("role")
	require.NoError(t, err)
	assert.Equal(t, `"v2"`, string(mustEntry(patch, "charter.purpose")),
		"a profile link moved to a store file of the same size and mtime; the new target must invalidate")
}

func TestRefreshSeesAnEditInsideTheStaleWindow(t *testing.T) {
	dir := t.TempDir()
	writeOutfit(t, dir, "top", "[system]\nmodel = \"first\"\n")
	o := outfit.New(dir)
	o.SetStaleWindow(time.Hour)

	patch, err := o.Load("top")
	require.NoError(t, err)
	require.Equal(t, `"first"`, string(mustEntry(patch, "system.model")))

	writeOutfit(t, dir, "top", "[system]\nmodel = \"second\"\n")
	patch, err = o.Load("top")
	require.NoError(t, err)
	require.Equal(t, `"first"`, string(mustEntry(patch, "system.model")), "an ordinary load inside the window may answer from the cache")

	o.Refresh()
	patch, err = o.Load("top")
	require.NoError(t, err)
	assert.Equal(t, `"second"`, string(mustEntry(patch, "system.model")), "Refresh must look at the disk now, whatever the window says")
}
