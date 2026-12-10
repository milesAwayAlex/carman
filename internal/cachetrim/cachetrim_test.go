package cachetrim

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const kib = 1 << 10

var now = time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)

func put(t *testing.T, path string, size int, age time.Duration) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", size)), 0o644); err != nil {
		t.Fatal(err)
	}
	at := now.Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	return path
}

// pipHTTP is where pip keeps a response of the key's (its metadata; with
// .body, its body): http-v2/a/b/c/d/e/SHA224.
func pipHTTP(dir, key string) string {
	h := fmt.Sprintf("%x", sha256.Sum224([]byte(key)))
	return filepath.Join(append(append([]string{dir, "http-v2"}, strings.Split(h[:5], "")...), h)...)
}

// pnpmFile is a content file of pnpm's store, as pnpm names one (the
// hash's first two hex digits, then the rest), under v10/files or
// v10/index.
func pnpmFile(dir, part, key, suffix string) string {
	h := fmt.Sprintf("%x", sha512.Sum512([]byte(key)))
	return filepath.Join(dir, "v10", part, h[:2], h[2:]+suffix)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func rules(bound int64) Rules {
	return Rules{Bound: bound, Keep: time.Hour, Now: func() time.Time { return now }}
}

// TestR6_GoCacheTrimmedOldestFirstNeverWhatABuildUses: Go's build cache
// over its bound loses its entries oldest first, down to three quarters of
// the bound, and keeps every entry whose time is within Keep plus Go's
// hour (an entry a build used within Keep), its README and trim.txt, and
// the fuzz corpus, which nothing makes again.
func TestR6_GoCacheTrimmedOldestFirstNeverWhatABuildUses(t *testing.T) {
	dir := t.TempDir()
	var old []string
	for i := 0; i < 8; i++ {
		// Eight entries of 256 KiB, the oldest nine hours old.
		old = append(old, put(t, filepath.Join(dir, fmt.Sprintf("%02x", i), fmt.Sprintf("%064x-d", i)), 256*kib, time.Duration(9-i)*time.Hour))
	}
	// An executable entry: a directory with the binary in it.
	exe := filepath.Join(dir, "0a", "ffff-d")
	put(t, filepath.Join(exe, "tool"), 64*kib, 0)
	os.Chtimes(exe, now.Add(-10*time.Hour), now.Add(-10*time.Hour))
	// Used within the last two hours: Keep (1h) plus Go's hour.
	recent := put(t, filepath.Join(dir, "0b", "aaaa-d"), 256*kib, 110*time.Minute)
	index := put(t, filepath.Join(dir, "0c", "bbbb-a"), 1, 30*time.Minute)
	readme := put(t, filepath.Join(dir, "README"), 100, 100*time.Hour)
	trim := put(t, filepath.Join(dir, "trim.txt"), 10, 100*time.Hour)
	fuzz := put(t, filepath.Join(dir, "fuzz", "pkg", "FuzzX", "corpus"), 64*kib, 100*time.Hour)
	stray := put(t, filepath.Join(dir, "0d", "notanentry"), 64*kib, 100*time.Hour)

	before, _ := usage(dir)
	res, err := Trim(Cache{Kind: Go, Dir: dir}, rules(before/2))
	if err != nil {
		t.Fatal(err)
	}
	if res.Removed == 0 || res.After > before/2/4*3+4*kib {
		t.Fatalf("not brought under three quarters of the bound: %+v (before %d)", res, before)
	}
	if exists(exe) {
		t.Error("the oldest entry, an executable's directory, is left")
	}
	// Oldest first: once one is left, every newer one is.
	left := false
	for _, p := range old {
		if exists(p) {
			left = true
		} else if left {
			t.Errorf("%s went while an older entry stayed", p)
		}
	}
	if !left {
		t.Error("every old entry went, though fewer bring it under the mark")
	}
	for _, p := range []string{recent, index, readme, trim, fuzz, stray} {
		if !exists(p) {
			t.Errorf("%s was removed", p)
		}
	}
}

// TestR6_GoCacheUnderItsBoundOrAllRecentIsLeft: a cache under its bound is
// not touched, and one over it whose entries were all used lately is left
// whole and said to be over.
func TestR6_GoCacheUnderItsBoundOrAllRecentIsLeft(t *testing.T) {
	dir := t.TempDir()
	a := put(t, filepath.Join(dir, "00", "aa-d"), 64*kib, 100*time.Hour)
	res, err := Trim(Cache{Kind: Go, Dir: dir}, rules(1<<30))
	if err != nil || res.Removed != 0 || !exists(a) || res.Short {
		t.Fatalf("under its bound: %+v, %v", res, err)
	}
	dir = t.TempDir()
	var all []string
	for i := 0; i < 4; i++ {
		all = append(all, put(t, filepath.Join(dir, fmt.Sprintf("%02x", i), "e-d"), 64*kib, 119*time.Minute))
	}
	res, err = Trim(Cache{Kind: Go, Dir: dir}, rules(64*kib))
	if err != nil || res.Removed != 0 || !res.Short {
		t.Fatalf("all used lately: %+v, %v", res, err)
	}
	for _, p := range all {
		if !exists(p) {
			t.Errorf("%s was removed", p)
		}
	}
}

// npm's cache as cacache lays it out.
type npmCache struct {
	t    *testing.T
	root string
}

func (c npmCache) content(body string, age time.Duration) (integrity, path string) {
	sum := sha512.Sum512([]byte(body))
	h := hex.EncodeToString(sum[:])
	path = filepath.Join(c.root, "_cacache", "content-v2", "sha512", h[:2], h[2:4], h[4:])
	put(c.t, path, 0, age)
	os.WriteFile(path, []byte(body), 0o644)
	at := now.Add(-age)
	os.Chtimes(path, at, at)
	return "sha512-" + base64.StdEncoding.EncodeToString(sum[:]), path
}

func (c npmCache) bucket(name string, age time.Duration, integrities ...string) string {
	var lines []string
	for i, in := range integrities {
		lines = append(lines, fmt.Sprintf("%040x\t{\"key\":\"k%d\",\"integrity\":%q,\"time\":1}", i, i, in))
	}
	// A line that removed an entry names no content.
	lines = append(lines, fmt.Sprintf("%040x\t{\"key\":\"gone\",\"integrity\":null,\"time\":2}", 9))
	p := filepath.Join(c.root, "_cacache", "index-v5", name[:2], name[2:4], name[4:])
	put(c.t, p, 0, age)
	os.WriteFile(p, []byte("\n"+strings.Join(lines, "\n")+"\n"), 0o644)
	at := now.Add(-age)
	os.Chtimes(p, at, at)
	return p
}

// TestR6_NpmCacheLosesContentOnlyAfterItsIndex: content an index file
// names is never removed while the index file is there (npm fails every
// later install of it with ENOENT otherwise); index files go oldest first,
// what only they named waits a pass with its time set to now, and goes on
// the next pass Keep later; content nobody names that is old goes at once,
// and a stopped install's tmp files too.
func TestR6_NpmCacheLosesContentOnlyAfterItsIndex(t *testing.T) {
	c := npmCache{t: t, root: t.TempDir()}
	big := strings.Repeat("a", 128*kib)
	inOld, pOld := c.content(big+"old", 50*time.Hour)
	inShared, pShared := c.content(big+"shared", 50*time.Hour)
	inNew, pNew := c.content(big+"new", 50*time.Hour)
	_, pOrphan := c.content(big+"orphan", 3*time.Hour)
	_, pYoungOrphan := c.content(big+"young", 10*time.Minute)
	tmp := put(t, filepath.Join(c.root, "_cacache", "tmp", "abc"), 64*kib, 5*time.Hour)
	bOld := c.bucket("aabbcc", 40*time.Hour, inOld, inShared)
	bNew := c.bucket("ddeeff", 30*time.Minute, inShared, inNew)
	logs := put(t, filepath.Join(c.root, "_logs", "x.log"), 64*kib, 100*time.Hour)

	r := rules(200 * kib)
	res, err := Trim(Cache{Kind: Npm, Dir: c.root}, r)
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{pOrphan: false, tmp: false, pYoungOrphan: true, bOld: false, bNew: true,
		pOld: true, pShared: true, pNew: true, logs: true} {
		if exists(p) != want {
			t.Errorf("after the first pass, %s there: %v, want %v (%+v)", p, exists(p), want, res)
		}
	}
	if info, err := os.Stat(pOld); err != nil || !info.ModTime().After(now.Add(-time.Minute)) {
		t.Errorf("content only the removed index named does not wait with its time set to now: %v %v", info, err)
	}
	if res.Pending == 0 {
		t.Errorf("nothing said to be left for a later pass: %+v", res)
	}
	// Within Keep it stays; after it, it goes. What an index still names
	// stays whatever its age.
	r.Now = func() time.Time { return now.Add(30 * time.Minute) }
	if _, err := Trim(Cache{Kind: Npm, Dir: c.root}, r); err != nil || !exists(pOld) || !exists(pShared) || !exists(bNew) {
		t.Fatalf("content went within Keep of its index: %v", err)
	}
	later := now.Add(2 * time.Hour)
	r.Now = func() time.Time { return later }
	res, err = Trim(Cache{Kind: Npm, Dir: c.root}, r)
	if err != nil || exists(pOld) || exists(pYoungOrphan) {
		t.Fatalf("content no index names, past Keep, is left: %+v %v", res, err)
	}
	// The last index file may go now, but not the content it named.
	for _, p := range []string{pShared, pNew} {
		info, err := os.Stat(p)
		if err != nil {
			t.Errorf("%s went in the pass that took the index naming it", p)
		} else if !exists(bNew) && !info.ModTime().Equal(later) {
			t.Errorf("%s, named only by the index file removed now, does not wait: %v", p, info.ModTime())
		}
	}
}

// TestR6_ToolCachesAreLeftWhileTheToolRuns: npm's, pnpm's and pip's caches
// say nothing of when a file was used, so none is touched while its tool
// runs in the pod; Go's is, its entries' times saying when they were used.
func TestR6_ToolCachesAreLeftWhileTheToolRuns(t *testing.T) {
	r := rules(64 * kib)
	r.Busy = func(Kind) bool { return true }
	for _, k := range []Kind{Npm, Pnpm, Pip} {
		dir := t.TempDir()
		p := put(t, filepath.Join(dir, "_cacache", "tmp", "x"), 128*kib, 100*time.Hour)
		if k != Npm {
			p = put(t, filepath.Join(dir, "files", "00", "x"), 128*kib, 100*time.Hour)
		}
		res, err := Trim(Cache{Kind: k, Dir: dir}, r)
		if err != nil || res.Skipped == "" || !exists(p) {
			t.Errorf("%s while it runs: %+v, %v", k, res, err)
		}
	}
	dir := t.TempDir()
	p := put(t, filepath.Join(dir, "00", "x-d"), 128*kib, 100*time.Hour)
	if res, err := Trim(Cache{Kind: Go, Dir: dir}, r); err != nil || exists(p) {
		t.Errorf("Go's cache is held back by a busy tool: %+v, %v", res, err)
	}
}

// TestR6_StoreFilesByAgeAndNotWhatAProjectLinks: pnpm's store and pip's
// cache lose files older than Keep, oldest first; a file a project links to
// (a second link) frees nothing and is left.
func TestR6_StoreFilesByAgeAndNotWhatAProjectLinks(t *testing.T) {
	for _, k := range []Kind{Pnpm, Pip} {
		dir := t.TempDir()
		name := func(key, suffix string) string {
			if k == Pip {
				return pipHTTP(dir, key) + suffix
			}
			return pnpmFile(dir, "files", key, suffix)
		}
		older := put(t, name("a", ""), 128*kib, 10*time.Hour)
		newer := put(t, name("b", ""), 128*kib, 9*time.Hour)
		young := put(t, name("c", ".body"), 128*kib, 30*time.Minute)
		if k == Pnpm {
			young = put(t, pnpmFile(dir, "index", "c", "-c@1.0.0.json"), 128*kib, 30*time.Minute)
		}
		linked := put(t, name("d", ""), 128*kib, 20*time.Hour)
		project := filepath.Join(t.TempDir(), "node_modules", "d")
		os.MkdirAll(filepath.Dir(project), 0o755)
		if err := os.Link(linked, project); err != nil {
			t.Skip("no hard links here")
		}
		// Over the bound by less than the oldest file: it alone goes.
		before, _ := usage(dir)
		r := rules(before - 1)
		r.Low = before - 64*kib
		res, err := Trim(Cache{Kind: k, Dir: dir}, r)
		if err != nil {
			t.Fatal(err)
		}
		if exists(older) || !exists(newer) || !exists(young) || !exists(linked) {
			t.Errorf("%s: older %v newer %v young %v linked %v (%+v)", k, exists(older), exists(newer), exists(young), exists(linked), res)
		}
	}
}

// TestR6_TheToolsAreKnownByTheirCommandLines: a process of npm, pnpm or
// pip is known by its program or the script its interpreter runs, and the
// harness (node with its own script) is none of them.
func TestR6_TheToolsAreKnownByTheirCommandLines(t *testing.T) {
	for _, c := range []struct {
		argv []string
		want Kind
	}{
		{[]string{"/usr/local/bin/node", "/usr/local/bin/npm", "install"}, Npm},
		{[]string{"npm install left-pad"}, Npm},
		{[]string{"node", "/usr/lib/node_modules/npm/bin/npx-cli.js", "x"}, Npm},
		{[]string{"/home/agent/.local/share/pnpm/pnpm", "add", "x"}, Pnpm},
		{[]string{"node", "/x/pnpm/bin/pnpm.cjs", "i"}, Pnpm},
		{[]string{"/usr/bin/python3", "-m", "pip", "install", "x"}, Pip},
		{[]string{"/usr/bin/python3", "/usr/local/bin/pip3", "install"}, Pip},
		{[]string{"pip3.12", "download"}, Pip},
		{[]string{"/usr/local/bin/node", "/usr/local/bin/claude", "--resume", "x"}, ""},
		{[]string{"go", "build", "./..."}, ""},
		{[]string{"bash", "-c", "npm install"}, ""},
	} {
		if got := kindOf(c.argv); got != c.want {
			t.Errorf("%q: %q, want %q", c.argv, got, c.want)
		}
	}
	proc := t.TempDir()
	os.MkdirAll(filepath.Join(proc, "12"), 0o755)
	os.WriteFile(filepath.Join(proc, "12", "cmdline"), []byte("node\x00/usr/local/bin/npm\x00ci\x00"), 0o644)
	os.MkdirAll(filepath.Join(proc, "self"), 0o755)
	os.WriteFile(filepath.Join(proc, "self", "cmdline"), []byte("pip\x00"), 0o644)
	busy := Running(proc)
	if !busy(Npm) || busy(Pip) || busy(Pnpm) {
		t.Errorf("from the fake proc: npm %v pip %v pnpm %v", busy(Npm), busy(Pip), busy(Pnpm))
	}
}

// TestR6_CachesAreFoundWhereTheToolsPutThem: each tool's setting, else its
// place under the home; a cache that is not there is not listed, nor Go's
// with GOCACHE=off, nor pip's with PIP_NO_CACHE_DIR.
func TestR6_CachesAreFoundWhereTheToolsPutThem(t *testing.T) {
	home, shared := t.TempDir(), t.TempDir()
	for _, d := range []string{filepath.Join(home, ".cache", "go-build", "00"), filepath.Join(home, ".cache", "go-build", "ff"), filepath.Join(home, ".npm", "_cacache"),
		filepath.Join(home, ".local", "share", "pnpm", "store", "v10", "files"), filepath.Join(home, ".cache", "pip", "http-v2"),
		filepath.Join(shared, "go-build", "00"), filepath.Join(shared, "go-build", "ff"), filepath.Join(shared, "npm", "_cacache")} {
		os.MkdirAll(d, 0o755)
	}
	env := map[string]string{"HOME": home}
	got := Find(func(k string) string { return env[k] }, shared)
	want := []Cache{{Go, filepath.Join(home, ".cache", "go-build")}, {Npm, filepath.Join(home, ".npm")},
		{Pnpm, filepath.Join(home, ".local", "share", "pnpm", "store")}, {Pip, filepath.Join(home, ".cache", "pip")}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("in the home: %v, want %v", got, want)
	}
	env = map[string]string{"HOME": home, "GOCACHE": filepath.Join(shared, "go-build"), "npm_config_cache": filepath.Join(shared, "npm"), "PIP_NO_CACHE_DIR": "1"}
	got = Find(func(k string) string { return env[k] }, shared)
	want = []Cache{{Go, filepath.Join(shared, "go-build")}, {Npm, filepath.Join(shared, "npm")}, {Pnpm, filepath.Join(home, ".local", "share", "pnpm", "store")}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("shared: %v, want %v", got, want)
	}
	env = map[string]string{"HOME": t.TempDir(), "GOCACHE": "off"}
	if got := Find(func(k string) string { return env[k] }); len(got) != 0 {
		t.Errorf("none there: %v", got)
	}
}

func TestR6_SizesAsTheValuesWriteThem(t *testing.T) {
	for s, want := range map[string]int64{"4Gi": 4 << 30, "512Mi": 512 << 20, "2.5Gi": 5 << 29, "10G": 10e9, "1048576": 1 << 20} {
		if got, err := ParseSize(s); err != nil || got != want {
			t.Errorf("%s: %d %v, want %d", s, got, err, want)
		}
	}
	for _, s := range []string{"", "four", "-1Gi", "4GB"} {
		if _, err := ParseSize(s); err == nil {
			t.Errorf("%q read as a size", s)
		}
	}
}

// TestR6_PipsMetadataAndBodyGoTogether: pip's http-v2 cache keeps a
// response's metadata and its body (NAME.body) apart; they go together,
// and neither while the other was written within Keep.
func TestR6_PipsMetadataAndBodyGoTogether(t *testing.T) {
	dir := t.TempDir()
	meta := put(t, pipHTTP(dir, "k1"), 4*kib, 2*time.Hour)
	body := put(t, pipHTTP(dir, "k1")+".body", 256*kib, 30*time.Hour)
	freshMeta := put(t, pipHTTP(dir, "k2"), 4*kib, 10*time.Minute)
	oldBody := put(t, pipHTTP(dir, "k2")+".body", 256*kib, 40*time.Hour)
	res, err := Trim(Cache{Kind: Pip, Dir: dir}, rules(64*kib))
	if err != nil {
		t.Fatal(err)
	}
	if exists(meta) || exists(body) {
		t.Errorf("an old pair is left: %v %v (%+v)", exists(meta), exists(body), res)
	}
	if !exists(freshMeta) || !exists(oldBody) {
		t.Errorf("a body went while its metadata is recent: %v %v", exists(freshMeta), exists(oldBody))
	}
}

// TestR6_OnePassAtATimeOnACache: a pass finds the cache held by another
// (a pod sharing it) and leaves it, rather than both bringing it down.
func TestR6_OnePassAtATimeOnACache(t *testing.T) {
	dir := t.TempDir()
	p := put(t, filepath.Join(dir, "00", "x-d"), 128*kib, 100*time.Hour)
	unlock, ok := lock(filepath.Join(dir, lockName))
	if !ok {
		t.Fatal("no lock")
	}
	res, err := Trim(Cache{Kind: Go, Dir: dir}, rules(64*kib))
	if err != nil || !exists(p) || res.Skipped == "" {
		t.Errorf("trimmed while another pass holds it: %+v %v", res, err)
	}
	unlock()
	if _, err := Trim(Cache{Kind: Go, Dir: dir}, rules(64*kib)); err != nil || exists(p) {
		t.Errorf("not trimmed once free: %v", err)
	}
}

// TestR6_GoEntryUsedSinceTheScanIsKept: an entry a build looks up between
// the trim's scan and its removal (Go sets its time to now, it being more
// than an hour old) is kept, though the scan found it old; the trim goes
// on to the next oldest.
func TestR6_GoEntryUsedSinceTheScanIsKept(t *testing.T) {
	dir := t.TempDir()
	var old []string
	for i := 0; i < 8; i++ {
		old = append(old, put(t, filepath.Join(dir, fmt.Sprintf("%02x", i), fmt.Sprintf("%064x-a", i)), 256*kib, time.Duration(9-i)*time.Hour))
	}
	exe := filepath.Join(dir, "0a", "ffff-d")
	put(t, filepath.Join(exe, "tool"), 64*kib, 0)
	os.Chtimes(exe, now.Add(-10*time.Hour), now.Add(-10*time.Hour))
	beforeRemove = func() {
		// A build that started after the scan uses the two oldest.
		for _, p := range []string{exe, old[0]} {
			if err := os.Chtimes(p, now, now); err != nil {
				t.Fatal(err)
			}
		}
	}
	defer func() { beforeRemove = nil }()
	before, _ := usage(dir)
	res, err := Trim(Cache{Kind: Go, Dir: dir}, rules(before/2))
	if err != nil {
		t.Fatal(err)
	}
	if !exists(exe) || !exists(old[0]) {
		t.Errorf("an entry used since the scan was removed: executable %v, oldest %v", exists(exe), exists(old[0]))
	}
	if exists(old[1]) || res.Removed == 0 {
		t.Errorf("the next oldest, not used, was left (%+v)", res)
	}
}

// TestR6_ASettingIsNotFollowedToWhatIsNotACache: a tool's setting that
// names a directory which is not its cache (a work tree, the home itself),
// or a cache outside the home and the shared caches (named, or reached by
// a link), is not taken; and the trim of pnpm's store or pip's cache, given
// a directory that is not one, removes nothing that is not of the tool's
// own layout.
func TestR6_ASettingIsNotFollowedToWhatIsNotACache(t *testing.T) {
	home, elsewhere := t.TempDir(), t.TempDir()
	work := filepath.Join(home, "work", "x")
	src := put(t, filepath.Join(work, "src", "main.go"), 64*kib, 48*time.Hour)
	notes := put(t, filepath.Join(work, "v10", "files", "00", "notes.txt"), 64*kib, 48*time.Hour)
	readme := put(t, filepath.Join(work, "http-v2", "README"), 64*kib, 48*time.Hour)
	os.MkdirAll(filepath.Join(work, ".git"), 0o755)
	// A real pip cache and a Go cache, outside the home.
	outPip := filepath.Join(elsewhere, "pip")
	outBody := put(t, pipHTTP(outPip, "k")+".body", 64*kib, 48*time.Hour)
	outGo := filepath.Join(elsewhere, "go-build")
	os.MkdirAll(filepath.Join(outGo, "00"), 0o755)
	os.MkdirAll(filepath.Join(outGo, "ff"), 0o755)
	// A directory in the home with one directory of a Go cache's names.
	data := filepath.Join(home, "data")
	put(t, filepath.Join(data, "00", "report-a"), 64*kib, 48*time.Hour)
	find := func(env map[string]string, shared ...string) []Cache {
		env["HOME"] = home
		return Find(func(k string) string { return env[k] }, shared...)
	}
	for _, env := range []map[string]string{
		{"PIP_CACHE_DIR": work}, {"npm_config_store_dir": work}, {"NPM_CONFIG_STORE_DIR": work}, {"XDG_CACHE_HOME": filepath.Join(home, "work"), "GOCACHE": work},
		{"PIP_CACHE_DIR": home}, {"PIP_CACHE_DIR": filepath.Join(home, "work")}, {"npm_config_store_dir": filepath.Join(home, "work")}, {"PIP_CACHE_DIR": outPip}, {"GOCACHE": outGo}, {"XDG_CACHE_HOME": elsewhere}, {"GOCACHE": data},
	} {
		if got := find(env); len(got) != 0 {
			t.Errorf("%v: taken %v", env, got)
		}
	}
	// The shared caches the platform mounts are taken.
	if got := find(map[string]string{"GOCACHE": outGo, "PIP_CACHE_DIR": outPip}, elsewhere); fmt.Sprint(got) != fmt.Sprint([]Cache{{Go, outGo}, {Pip, outPip}}) {
		t.Errorf("shared: %v", got)
	}
	// A link from the home to a cache elsewhere is not followed; one to a
	// cache within the home is, as the directory it leads to.
	os.MkdirAll(filepath.Join(home, ".cache"), 0o755)
	if err := os.Symlink(outPip, filepath.Join(home, ".cache", "pip")); err != nil {
		t.Fatal(err)
	}
	if got := find(map[string]string{}); len(got) != 0 {
		t.Errorf("a link out of the home: taken %v", got)
	}
	inPip := filepath.Join(home, "caches", "pip")
	os.MkdirAll(filepath.Join(inPip, "wheels"), 0o755)
	os.Remove(filepath.Join(home, ".cache", "pip"))
	os.Symlink(inPip, filepath.Join(home, ".cache", "pip"))
	if got := find(map[string]string{}); fmt.Sprint(got) != fmt.Sprint([]Cache{{Pip, inPip}}) {
		t.Errorf("a link within the home: %v", got)
	}

	// Given the work tree all the same, the trim removes nothing of it.
	for _, k := range []Kind{Pip, Pnpm} {
		if _, err := Trim(Cache{Kind: k, Dir: work}, rules(1)); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{src, notes, readme} {
			if !exists(p) {
				t.Errorf("%s: %s of a work tree was removed", k, p)
			}
		}
	}
	if !exists(outBody) {
		t.Error("the cache outside the home lost a file")
	}
}

// TestR6_NpmIndexNotReadToItsEndStopsThePass: an index bucket with a line
// longer than is read names content after that line that would look
// unnamed; the pass removes nothing rather than leave an index entry whose
// content is gone.
func TestR6_NpmIndexNotReadToItsEndStopsThePass(t *testing.T) {
	maxBucketLine = 4 * kib
	defer func() { maxBucketLine = 16 << 20 }()
	c := npmCache{t: t, root: t.TempDir()}
	in, p := c.content(strings.Repeat("a", 128*kib), 50*time.Hour)
	b := c.bucket("aabbcc", 10*time.Minute, "sha512-"+strings.Repeat("A", 8*kib), in)
	_, err := Trim(Cache{Kind: Npm, Dir: c.root}, rules(16*kib))
	if err == nil || !exists(p) || !exists(b) {
		t.Errorf("an index not read to its end: content there %v, index there %v, error %v", exists(p), exists(b), err)
	}
}

// TestR6_NpmIndexThatCannotBeReadStopsThePass: a bucket that cannot be
// opened, or a directory of buckets that cannot be listed, may name
// content that would look unnamed; the pass removes nothing and says so.
func TestR6_NpmIndexThatCannotBeReadStopsThePass(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads what its mode refuses")
	}
	for _, c := range []struct {
		name string
		lock func(bucket string) string
	}{
		{"a bucket that cannot be opened", func(b string) string { return b }},
		{"a directory of buckets that cannot be listed", filepath.Dir},
	} {
		t.Run(c.name, func(t *testing.T) {
			npm := npmCache{t: t, root: t.TempDir()}
			in, p := npm.content(strings.Repeat("a", 128*kib), 50*time.Hour)
			b := npm.bucket("aabbcc", 40*time.Hour, in)
			locked := c.lock(b)
			if err := os.Chmod(locked, 0); err != nil {
				t.Fatal(err)
			}
			defer os.Chmod(locked, 0o755)
			_, err := Trim(Cache{Kind: Npm, Dir: npm.root}, rules(16*kib))
			os.Chmod(locked, 0o755)
			if err == nil || !exists(p) || !exists(b) {
				t.Errorf("content there %v, index there %v, error %v", exists(p), exists(b), err)
			}
		})
	}
}

// TestR6_AGoCacheBesideTheCheckoutsOfASharedWorkTreeIsTrimmed: an attended
// agent whose pods share a standing agent's ~/work (workFrom, ADR 0119)
// may keep Go's build cache there, beside the checkouts, so that its
// children build warm (ADR new-go-cache). The directory that holds the
// checkouts is no work tree itself (no .git), so the cache is taken where
// its setting puts it, and trimmed by its bound; a checkout's files and
// Go's module cache beside it lose nothing. A setting that names a place
// inside a checkout is still not followed, and a pod whose GOCACHE does
// not name the shared one (the standing agent's) does not take it.
func TestR6_AGoCacheBesideTheCheckoutsOfASharedWorkTreeIsTrimmed(t *testing.T) {
	home := t.TempDir()
	work := filepath.Join(home, "work")
	src := put(t, filepath.Join(work, "repo", "main.go"), 64*kib, 48*time.Hour)
	os.MkdirAll(filepath.Join(work, "repo", ".git"), 0o755)
	gocache := filepath.Join(work, ".cache", "go-build")
	var old []string
	for i := 0; i < 8; i++ {
		old = append(old, put(t, filepath.Join(gocache, fmt.Sprintf("%02x", i), fmt.Sprintf("%064x-d", i)), 256*kib, time.Duration(9-i)*time.Hour))
	}
	os.MkdirAll(filepath.Join(gocache, "ff"), 0o755)
	recent := put(t, filepath.Join(gocache, "0b", "aaaa-d"), 256*kib, 30*time.Minute)
	gomod := filepath.Join(work, ".cache", "go-mod")
	mod := put(t, filepath.Join(gomod, "example.com", "m@v1.0.0", "m.go"), 64*kib, 48*time.Hour)
	inRepo := filepath.Join(work, "repo", ".cache", "go-build")
	os.MkdirAll(filepath.Join(inRepo, "00"), 0o755)
	os.MkdirAll(filepath.Join(inRepo, "ff"), 0o755)

	find := func(env map[string]string) []Cache {
		env["HOME"] = home
		return Find(func(k string) string { return env[k] })
	}
	got := find(map[string]string{"GOCACHE": gocache, "GOMODCACHE": gomod})
	if fmt.Sprint(got) != fmt.Sprint([]Cache{{Go, gocache}}) {
		t.Fatalf("with GOCACHE beside the checkouts: %v", got)
	}
	if got := find(map[string]string{"GOCACHE": inRepo}); len(got) != 0 {
		t.Errorf("a GOCACHE inside a checkout: taken %v", got)
	}
	if got := find(map[string]string{}); len(got) != 0 {
		t.Errorf("a pod whose GOCACHE is its own default: took %v", got)
	}

	before, _ := usage(gocache)
	res, err := Trim(got[0], rules(before/2))
	if err != nil {
		t.Fatal(err)
	}
	if res.Removed == 0 || exists(old[0]) || res.After > before/2/4*3+4*kib {
		t.Errorf("not trimmed oldest first to three quarters of the bound: %+v (before %d)", res, before)
	}
	for _, p := range []string{recent, src, mod} {
		if !exists(p) {
			t.Errorf("%s was removed", p)
		}
	}
}
