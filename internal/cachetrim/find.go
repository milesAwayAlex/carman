package cachetrim

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Find is the caches of this pod that are there, where the tools' own
// settings put them (getenv is os.Getenv): Go's GOCACHE, npm's
// npm_config_cache, pnpm's npm_config_store_dir, pip's PIP_CACHE_DIR, else
// where each keeps it by default under the home. Go's module cache is not
// one: its directories are read-only and a part of one missing is not
// noticed by Go, so it is left whole.
//
// A setting is not followed out of the home: a cache is taken only where
// it is, links resolved, within the home or one of shared (the caches the
// platform mounts for pods to share), and not the home itself nor in a
// work tree (a directory with .git) below it; and only
// where it has its tool's layout (Go's two-hex-digit directories, npm's
// _cacache, pnpm's vN/files, pip's http, http-v2 or wheels). Dir is the
// directory as resolved.
func Find(getenv func(string) string, shared ...string) []Cache {
	home := getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	cacheHome := getenv("XDG_CACHE_HOME")
	if cacheHome == "" && home != "" {
		cacheHome = filepath.Join(home, ".cache")
	}
	dataHome := getenv("XDG_DATA_HOME")
	if dataHome == "" && home != "" {
		dataHome = filepath.Join(home, ".local", "share")
	}
	first := func(vals ...string) string {
		for _, v := range vals {
			if v != "" {
				return v
			}
		}
		return ""
	}
	var roots []string
	for _, r := range append([]string{home}, shared...) {
		if r == "" || !filepath.IsAbs(r) {
			continue
		}
		if real, err := filepath.EvalSymlinks(r); err == nil {
			roots = append(roots, real)
		}
	}
	var out []Cache
	seen := map[string]bool{}
	add := func(k Kind, dir string) {
		if dir == "" || !filepath.IsAbs(dir) {
			return
		}
		real, err := filepath.EvalSymlinks(dir)
		if err != nil || seen[real] || !within(real, roots) || inWorkTree(real, roots) || !layout[k](real) {
			return
		}
		seen[real] = true
		out = append(out, Cache{Kind: k, Dir: real})
	}
	if g := getenv("GOCACHE"); g != "off" {
		add(Go, first(g, join(cacheHome, "go-build")))
	}
	add(Npm, first(getenv("npm_config_cache"), getenv("NPM_CONFIG_CACHE"), join(home, ".npm")))
	add(Pnpm, first(getenv("npm_config_store_dir"), getenv("NPM_CONFIG_STORE_DIR"), join(join(dataHome, "pnpm"), "store")))
	if getenv("PIP_NO_CACHE_DIR") == "" {
		add(Pip, first(getenv("PIP_CACHE_DIR"), join(cacheHome, "pip")))
	}
	return out
}

// within says whether dir is under one of roots, and not a root itself.
func within(dir string, roots []string) bool {
	for _, r := range roots {
		rel, err := filepath.Rel(r, dir)
		if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, "../") {
			return true
		}
	}
	return false
}

// inWorkTree says whether dir, or a directory between it and the root it
// is under, holds .git: a work tree is never a cache, whatever a setting
// says.
func inWorkTree(dir string, roots []string) bool {
	for d := dir; !slices.Contains(roots, d) && d != filepath.Dir(d); d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return true
		}
	}
	return false
}

func isDir(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.IsDir()
}

// layout says whether a directory has the shape of a kind's cache.
var layout = map[Kind]func(string) bool{
	// Go: the first and last of the 256 two-hex-digit directories it
	// makes at once.
	Go:  func(d string) bool { return isDir(filepath.Join(d, "00")) && isDir(filepath.Join(d, "ff")) },
	Npm: func(d string) bool { return isDir(filepath.Join(d, "_cacache")) },
	// pnpm: a store per layout version, vN/files.
	Pnpm: func(d string) bool {
		vs, _ := filepath.Glob(filepath.Join(d, "v[0-9]*", "files"))
		for _, v := range vs {
			if pnpmVersion.MatchString(filepath.Base(filepath.Dir(v))) && isDir(v) {
				return true
			}
		}
		return false
	},
	Pip: func(d string) bool {
		for _, s := range pipDirs {
			if isDir(filepath.Join(d, s)) {
				return true
			}
		}
		return false
	},
}

var pnpmVersion = regexp.MustCompile(`^v[0-9]+$`)

// pipDirs are the parts of pip's cache the trim walks: its HTTP caches
// (http-v2 since pip 23.3) and its built wheels.
var pipDirs = []string{"http", "http-v2", "wheels"}

// cacheFile says, of a path relative to a pnpm store or a pip cache,
// whether it is a file of the tool's own making there: pnpm's content and
// index files (vN/files/XX/HASH[-exec|-index.json],
// vN/index/XX/HASH-NAME@VERSION.json), pip's HTTP responses
// (http-v2/a/b/c/d/e/SHA224[.body], pip's own layout) and built wheels
// (wheels/ab/cd/ef/REST-OF-SHA224/FILE). Nothing else there is trimmed.
var cacheFile = map[Kind]*regexp.Regexp{
	Pnpm: regexp.MustCompile(`^v[0-9]+/(files|index)/[0-9a-f]{2}/[0-9a-f]{8,}[^/]*$`),
	Pip: regexp.MustCompile(`^(http|http-v2)/[0-9a-f]/[0-9a-f]/[0-9a-f]/[0-9a-f]/[0-9a-f]/[0-9a-f]{56}(\.body)?$` +
		`|^wheels/[0-9a-f]{2}/[0-9a-f]{2}/[0-9a-f]{2}/[0-9a-f]{50}/[^/]+$`),
}

func join(dir, name string) string {
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, name)
}

var (
	pipName  = regexp.MustCompile(`^pip[0-9.]*$`)
	toolName = map[string]Kind{
		"npm": Npm, "npx": Npm, "npm-cli.js": Npm, "npx-cli.js": Npm,
		"pnpm": Pnpm, "pnpx": Pnpm, "pnpm.cjs": Pnpm, "pnpm.mjs": Pnpm, "pnpx.cjs": Pnpm,
	}
)

// Running says, for a kind, whether a process of its tool runs here, from
// the command lines under proc (/proc): its program, or the script an
// interpreter runs (node's npm-cli.js, python's -m pip).
func Running(proc string) func(Kind) bool {
	return func(k Kind) bool {
		dirs, err := os.ReadDir(proc)
		if err != nil {
			return false
		}
		for _, d := range dirs {
			if strings.Trim(d.Name(), "0123456789") != "" {
				continue
			}
			b, err := os.ReadFile(filepath.Join(proc, d.Name(), "cmdline"))
			if err != nil || len(b) == 0 {
				continue
			}
			if kindOf(strings.Split(string(bytes.TrimRight(b, "\x00")), "\x00")) == k {
				return true
			}
		}
		return false
	}
}

func kindOf(argv []string) Kind {
	for i, a := range argv {
		if i > 1 {
			break
		}
		// A program that sets its title (npm does) has it all in argv[0].
		if f := strings.Fields(a); len(f) > 0 {
			a = f[0]
		}
		base := filepath.Base(a)
		if k, ok := toolName[base]; ok {
			return k
		}
		if pipName.MatchString(base) {
			return Pip
		}
	}
	for i := 1; i+1 < len(argv); i++ {
		if argv[i] == "-m" && pipName.MatchString(argv[i+1]) {
			return Pip
		}
	}
	return ""
}
