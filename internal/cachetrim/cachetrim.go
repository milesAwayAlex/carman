// Package cachetrim holds the regenerable caches of an agent's pod to a
// size (ADR new-disk-guard): Go's build cache, npm's, pnpm's store and
// pip's. A cache over its bound is brought down to a lower mark, oldest
// first, and never by what a build may be using:
//
//   - Go's build cache: only its entries (NAME-a and NAME-d in the 256
//     two-hex-digit directories), never its README, trim.txt or the fuzz
//     corpus. Go sets an entry's time when a build uses it, if that time is
//     more than an hour old (go/src/cmd/go/internal/cache), so an entry
//     whose time is older than Keep plus that hour was not used within
//     Keep. A build that looked an entry up within Keep keeps it. Go treats
//     a missing entry as a miss and builds again; another pod's build on a
//     shared cache is held by the same rule.
//   - npm's cache: an index entry that points at content which is gone
//     fails every later install of that package with ENOENT until the
//     cache is verified (tried with npm 10), while a missing index entry is
//     a miss. So index files go first, the content only they named has its
//     time set to now, and content goes only when no index names it and its
//     time is older than Keep: on a later pass, after any install that read
//     the index has had Keep to read the content.
//   - pnpm's store and pip's cache: files older than Keep, and only the
//     files of the tool's own layout (pnpm's vN/files and vN/index, pip's
//     http, http-v2 and wheels, each by the shape of its names). A file a
//     project links to (more than one link) is left: removing it frees
//     nothing. pnpm fetches again a package whose files are gone (tried
//     with pnpm 10).
//
// Find takes a cache only within the home or the caches the platform
// shares, and only where it has its tool's layout: a setting that names
// another directory is not followed.
//
// npm, pnpm and pip do not say when they used a file, so their caches are
// not touched while a process of theirs runs in the pod (Busy).
package cachetrim

import (
	"bufio"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Kind is which tool's cache it is.
type Kind string

const (
	Go   Kind = "go"
	Npm  Kind = "npm"
	Pnpm Kind = "pnpm"
	Pip  Kind = "pip"
)

// Cache is one cache in the pod.
type Cache struct {
	Kind Kind
	// Dir is the cache's directory: GOCACHE, npm's cache (which holds
	// _cacache), pnpm's store, pip's cache.
	Dir string
}

// Rules say when a cache is trimmed and how far.
type Rules struct {
	// Bound is the size, in bytes on disk, over which a cache is trimmed.
	Bound int64
	// Low is what it is brought down to; three quarters of Bound when zero.
	Low int64
	// Keep: nothing used (Go) or written (the others) within it is removed.
	// An hour when zero.
	Keep time.Duration
	// Now is the clock; time.Now when nil.
	Now func() time.Time
	// Busy says whether a process of the tool runs here; nil: none.
	Busy func(Kind) bool
}

// lockName is the file in a cache's directory that a pass holds locked.
const lockName = ".trim.lock"

// GoMtimeInterval is how old an entry's time must be before Go sets it
// again on use: an entry's time may be this much older than its last use.
const GoMtimeInterval = time.Hour

// Result is what one trim did.
type Result struct {
	Cache
	// Before and After are the cache's size on disk.
	Before, After int64
	// Removed is how many entries or files went, Freed the bytes they held.
	Removed int
	Freed   int64
	// Pending is npm's content left for a later pass: what only the index
	// files removed now named.
	Pending int64
	// Skipped says why nothing was done, where nothing was.
	Skipped string
	// Short: still over the bound, nothing more old enough to remove.
	Short bool
}

func (r Rules) low() int64 {
	if r.Low > 0 {
		return r.Low
	}
	return r.Bound / 4 * 3
}

func (r Rules) keep() time.Duration {
	if r.Keep > 0 {
		return r.Keep
	}
	return time.Hour
}

func (r Rules) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Trim brings the cache under the rules' bound, if it is over it.
func Trim(c Cache, r Rules) (Result, error) {
	res := Result{Cache: c}
	if r.Bound <= 0 {
		return res, errors.New("no bound")
	}
	root := c.Dir
	if c.Kind == Npm {
		root = filepath.Join(c.Dir, "_cacache")
	}
	// One pass at a time on a cache, which pods may share: two would each
	// remove what brings it down to the mark. Taken before the walk, so
	// that a pod that finds it held does not walk the cache too.
	unlock, ok := lock(filepath.Join(c.Dir, lockName))
	if !ok {
		res.Skipped = "another pass trims it"
		return res, nil
	}
	defer unlock()
	size, err := usage(root)
	if err != nil {
		return res, err
	}
	res.Before, res.After = size, size
	if size <= r.Bound {
		return res, nil
	}
	if c.Kind != Go && r.Busy != nil && r.Busy(c.Kind) {
		res.Skipped = string(c.Kind) + " runs here"
		return res, nil
	}
	switch c.Kind {
	case Go:
		err = trimGo(c.Dir, r, &res)
	case Npm:
		err = trimNpm(root, r, &res)
	case Pnpm, Pip:
		err = trimFiles(c.Dir, c.Kind, r, &res)
	default:
		return res, fmt.Errorf("no rule for a cache of %s", c.Kind)
	}
	if after, uerr := usage(root); uerr == nil {
		res.After = after
	}
	res.Short = res.After-res.Pending > r.Bound
	return res, err
}

// entry is what may be removed: a file, or a directory as a whole.
type entry struct {
	path  string
	mtime time.Time // the latest of its files' times, for the order
	size  int64     // what removing it frees
	dir   bool
	also  []string // files that go with it (pip's body beside its metadata)
	// seen is each path's time as the scan read it (path, then also), to
	// be read again just before it goes.
	seen []time.Time
}

func oldestFirst(es []entry) {
	sort.SliceStable(es, func(i, j int) bool { return es[i].mtime.Before(es[j].mtime) })
}

// beforeRemove is called between the scan and the removal; for tests.
var beforeRemove func()

// unchanged says whether each of e's files has still the time the scan
// read. One whose time changed was used or written since (Go sets an
// entry's time when a build uses it; another pass sets npm's content's):
// it stays. Reading again just before removing makes the window between
// the scan, which on a large cache takes a while, and the removal one of
// a file's.
func unchanged(e entry) bool {
	for i, p := range append([]string{e.path}, e.also...) {
		info, err := os.Lstat(p)
		if err != nil {
			continue // gone already: nothing of it is used
		}
		if i >= len(e.seen) || !info.ModTime().Equal(e.seen[i]) {
			return false
		}
	}
	return true
}

// remove removes es, oldest first, while the cache is over low.
func remove(es []entry, low int64, res *Result) {
	oldestFirst(es)
	if beforeRemove != nil {
		beforeRemove()
	}
	for _, e := range es {
		if res.Before-res.Freed-res.Pending <= low {
			return
		}
		if !unchanged(e) {
			continue
		}
		var err error
		if e.dir {
			err = os.RemoveAll(e.path)
		} else {
			err = os.Remove(e.path)
		}
		for _, a := range e.also {
			_ = os.Remove(a)
		}
		if err == nil {
			res.Removed++
			res.Freed += e.size
		}
	}
}

var hexDir = regexp.MustCompile(`^[0-9a-f]{2}$`)

func trimGo(dir string, r Rules, res *Result) error {
	cutoff := r.now().Add(-r.keep() - GoMtimeInterval)
	subs, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var es []entry
	for _, s := range subs {
		if !s.IsDir() || !hexDir.MatchString(s.Name()) {
			continue
		}
		names, err := os.ReadDir(filepath.Join(dir, s.Name()))
		if err != nil {
			continue
		}
		for _, n := range names {
			if !strings.HasSuffix(n.Name(), "-a") && !strings.HasSuffix(n.Name(), "-d") {
				continue
			}
			p := filepath.Join(dir, s.Name(), n.Name())
			info, err := os.Lstat(p)
			if err != nil || !info.ModTime().Before(cutoff) {
				continue
			}
			e := entry{path: p, mtime: info.ModTime(), dir: info.IsDir(), seen: []time.Time{info.ModTime()}}
			if e.dir {
				e.size, _ = usage(p)
			} else {
				e.size = freed(info)
			}
			es = append(es, e)
		}
	}
	remove(es, r.low(), res)
	return nil
}

// trimFiles removes files older than Keep, oldest first, and only the
// files of the tool's own layout (cacheFile), in the parts of the cache it
// keeps them in: a directory named by a setting that is not the tool's
// cache loses nothing. A file and the same name with .body (pip's http-v2
// cache keeps a response's metadata and its body apart) go together, when
// both are old enough: metadata left without its body is not a miss.
func trimFiles(dir string, k Kind, r Rules, res *Result) error {
	cutoff := r.now().Add(-r.keep())
	groups := map[string]*entry{}
	var order []string
	young := map[string]bool{}
	var parts []string
	switch k {
	case Pnpm:
		vs, _ := filepath.Glob(filepath.Join(dir, "v[0-9]*"))
		for _, v := range vs {
			parts = append(parts, filepath.Join(v, "files"), filepath.Join(v, "index"))
		}
	case Pip:
		for _, s := range pipDirs {
			parts = append(parts, filepath.Join(dir, s))
		}
	}
	known := cacheFile[k]
	visit := func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if rel, err := filepath.Rel(dir, p); err != nil || known == nil || !known.MatchString(filepath.ToSlash(rel)) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		key := strings.TrimSuffix(p, ".body")
		if !info.ModTime().Before(cutoff) || links(info) > 1 {
			young[key] = true
			return nil
		}
		g := groups[key]
		if g == nil {
			g = &entry{mtime: info.ModTime()}
			groups[key] = g
			order = append(order, key)
		}
		if g.path == "" {
			g.path = p
		} else {
			g.also = append(g.also, p)
		}
		g.seen = append(g.seen, info.ModTime())
		if info.ModTime().After(g.mtime) {
			g.mtime = info.ModTime()
		}
		g.size += freed(info)
		return nil
	}
	var err error
	for _, part := range parts {
		if !isDir(part) {
			continue // not there, or a link: not followed
		}
		if werr := filepath.WalkDir(part, visit); werr != nil && err == nil {
			err = werr
		}
	}
	var es []entry
	for _, k := range order {
		if !young[k] {
			es = append(es, *groups[k])
		}
	}
	remove(es, r.low(), res)
	return err
}

// npm's cache (cacache): index-v5 holds buckets of lines "HASH\tJSON",
// each JSON with the integrity of the content it names; content-v2 holds
// the content at ALGO/HEX[0:2]/HEX[2:4]/HEX[4:].
func trimNpm(root string, r Rules, res *Result) error {
	start := r.now()
	cutoff := start.Add(-r.keep())
	low := r.low()
	buckets, err := readBuckets(filepath.Join(root, "index-v5"))
	if err != nil {
		return err
	}
	refs := map[string]int{}
	for _, b := range buckets {
		for _, c := range b.content {
			refs[c]++
		}
	}
	// What an install that was stopped left in tmp, and content no index
	// names that has been so for Keep.
	var orphans []entry
	gone := map[string]bool{}
	walkFiles(filepath.Join(root, "tmp"), func(p string, info fs.FileInfo) {
		if info.ModTime().Before(cutoff) {
			orphans = append(orphans, entry{path: p, mtime: info.ModTime(), size: freed(info), seen: []time.Time{info.ModTime()}})
		}
	})
	content := map[string]fs.FileInfo{}
	walkFiles(filepath.Join(root, "content-v2"), func(p string, info fs.FileInfo) {
		content[p] = info
		if refs[p] == 0 && info.ModTime().Before(cutoff) {
			orphans = append(orphans, entry{path: p, mtime: info.ModTime(), size: freed(info), seen: []time.Time{info.ModTime()}})
		}
	})
	before := res.Freed
	remove(orphans, low, res)
	if res.Freed > before {
		for _, o := range orphans {
			if _, err := os.Lstat(o.path); errors.Is(err, fs.ErrNotExist) {
				gone[o.path] = true
			}
		}
	}
	// Then index files, oldest first: what only they named is left for a
	// later pass, its time set to now.
	sort.SliceStable(buckets, func(i, j int) bool { return buckets[i].mtime.Before(buckets[j].mtime) })
	for _, b := range buckets {
		if res.Before-res.Freed-res.Pending <= low {
			break
		}
		if !b.mtime.Before(cutoff) {
			break
		}
		info, err := os.Lstat(b.path)
		if err != nil || !info.ModTime().Equal(b.mtime) {
			continue // written to since it was read
		}
		// The content only it names has its time set first, so that a
		// pass in another pod sharing the cache never sees it nameless
		// and old.
		own := map[string]int{}
		for _, c := range b.content {
			own[c]++
		}
		var only []string
		for _, c := range b.content {
			if refs[c] == own[c] && !gone[c] && !slices.Contains(only, c) {
				if _, ok := content[c]; ok {
					only = append(only, c)
				}
			}
		}
		now := r.now()
		for _, c := range only {
			_ = os.Chtimes(c, now, now)
		}
		if err := os.Remove(b.path); err != nil {
			continue
		}
		res.Removed++
		res.Freed += freed(info)
		for _, c := range b.content {
			refs[c]--
		}
		for _, c := range only {
			res.Pending += freed(content[c])
		}
	}
	// An install that put content again while it went: an index file
	// written since the start that names content removed now goes too, so
	// that it is a miss and not ENOENT.
	if len(gone) > 0 {
		again, _ := readBuckets(filepath.Join(root, "index-v5"))
		for _, b := range again {
			if b.mtime.Before(start.Add(-time.Second)) {
				continue
			}
			for _, c := range b.content {
				if gone[c] {
					_ = os.Remove(b.path)
					break
				}
			}
		}
	}
	return nil
}

type bucket struct {
	path    string
	mtime   time.Time
	content []string
}

func readBuckets(dir string) ([]bucket, error) {
	var out []bucket
	root := filepath.Dir(dir)
	// A bucket, or a directory of them, that cannot be read may name
	// content that would then look unnamed, and go while its index stays
	// (ENOENT): the pass stops. One that is gone since the walk listed it
	// names nothing.
	unread := func(p string, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("npm's index %s: %w", p, err)
	}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == dir && errors.Is(err, fs.ErrNotExist) {
				return filepath.SkipAll
			}
			return unread(p, err)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return unread(p, err)
		}
		b := bucket{path: p, mtime: info.ModTime()}
		f, err := os.Open(p)
		if err != nil {
			return unread(p, err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, min(64<<10, maxBucketLine)), maxBucketLine)
		for sc.Scan() {
			_, js, ok := strings.Cut(sc.Text(), "\t")
			if !ok {
				continue
			}
			var line struct {
				Integrity *string `json:"integrity"`
			}
			if json.Unmarshal([]byte(js), &line) != nil || line.Integrity == nil {
				continue
			}
			b.content = append(b.content, contentPaths(root, *line.Integrity)...)
		}
		f.Close()
		if err := sc.Err(); err != nil {
			// Not read to its end: as one that cannot be read.
			return fmt.Errorf("npm's index %s: %w", p, err)
		}
		out = append(out, b)
		return nil
	})
	return out, err
}

// maxBucketLine is the longest line of an index bucket read.
var maxBucketLine = 16 << 20

// contentPaths are where cacache keeps the content of an integrity string
// (one or more of ALGO-BASE64, with ?OPTIONS).
func contentPaths(root, integrity string) []string {
	var out []string
	for _, tok := range strings.Fields(integrity) {
		algo, b64, ok := strings.Cut(tok, "-")
		if !ok {
			continue
		}
		b64, _, _ = strings.Cut(b64, "?")
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(raw) < 3 {
			continue
		}
		h := hex.EncodeToString(raw)
		out = append(out, filepath.Join(root, "content-v2", algo, h[:2], h[2:4], h[4:]))
	}
	return out
}

func walkFiles(dir string, f func(string, fs.FileInfo)) {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			f(p, info)
		}
		return nil
	})
}

// usage is the size on disk of what is under dir, each file once however
// many links it has there.
func usage(dir string) (int64, error) {
	seen := map[fileID]bool{}
	var total int64
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == dir {
				return err
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if id, ok := idOf(info); ok {
			if seen[id] {
				return nil
			}
			seen[id] = true
		}
		total += onDisk(info)
		return nil
	})
	return total, err
}

// freed is what removing a file frees: nothing while another link holds it.
func freed(info fs.FileInfo) int64 {
	if links(info) > 1 {
		return 0
	}
	return onDisk(info)
}

// ParseSize reads a size as the chart's values write it: bytes, or a
// number with Ki, Mi, Gi, Ti (powers of 1024) or K, M, G, T (of 1000).
func ParseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	units := []struct {
		suffix string
		n      float64
	}{{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"K", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}}
	mult := 1.0
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			s, mult = strings.TrimSuffix(s, u.suffix), u.n
			break
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 || v*mult > 1<<62 {
		return 0, fmt.Errorf("not a size: %q (bytes, or a number with Ki, Mi, Gi, Ti, K, M, G or T)", s)
	}
	return int64(v * mult), nil
}

// Human writes a size for a person.
func Human(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%d KiB", n>>10)
	}
}
