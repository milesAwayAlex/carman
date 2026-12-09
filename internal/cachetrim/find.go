package cachetrim

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Find is the caches of this pod that are there, where the tools' own
// settings put them (getenv is os.Getenv): Go's GOCACHE, npm's
// npm_config_cache, pnpm's npm_config_store_dir, pip's PIP_CACHE_DIR, else
// where each keeps it by default under the home. Go's module cache is not
// one: its directories are read-only and a part of one missing is not
// noticed by Go, so it is left whole.
func Find(getenv func(string) string) []Cache {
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
	var out []Cache
	seen := map[string]bool{}
	add := func(k Kind, dir string, must string) {
		if dir == "" || !filepath.IsAbs(dir) {
			return
		}
		dir = filepath.Clean(dir)
		if seen[dir] {
			return
		}
		if info, err := os.Stat(filepath.Join(dir, must)); err != nil || !info.IsDir() {
			return
		}
		seen[dir] = true
		out = append(out, Cache{Kind: k, Dir: dir})
	}
	if g := getenv("GOCACHE"); g != "off" {
		add(Go, first(g, join(cacheHome, "go-build")), ".")
	}
	add(Npm, first(getenv("npm_config_cache"), getenv("NPM_CONFIG_CACHE"), join(home, ".npm")), "_cacache")
	// pnpm keeps a store per layout version (v3, v10) under the store.
	store := first(getenv("npm_config_store_dir"), getenv("NPM_CONFIG_STORE_DIR"), join(join(dataHome, "pnpm"), "store"))
	add(Pnpm, store, ".")
	if getenv("PIP_NO_CACHE_DIR") == "" {
		add(Pip, first(getenv("PIP_CACHE_DIR"), join(cacheHome, "pip")), ".")
	}
	return out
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
