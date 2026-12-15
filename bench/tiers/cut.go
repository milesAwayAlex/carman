package main

import (
	"bufio"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// cutMirror makes a bare repository at out holding only what the case's
// run may see: its default branch at the starting commit and the other
// branches the brief names as they stood, each with its history and
// nothing after; no tags, no other ref. It is served read-write to the
// run, so that what the run pushes is its result.
func cutMirror(c RunCase, source, out string) error {
	if _, err := os.Stat(out); err == nil {
		return fmt.Errorf("%s is there already", out)
	}
	if _, err := git(filepath.Dir(out), "init", "-q", "--bare", "-b", c.Branch, out); err != nil {
		return err
	}
	refs := map[string]string{c.Branch: c.Commit}
	for b, id := range c.Refs {
		refs[b] = id
	}
	names := make([]string, 0, len(refs))
	for b := range refs {
		names = append(names, b)
	}
	sort.Strings(names)
	for _, b := range names {
		// Pushed from the clone, which it does not change: a fetch by id
		// needs the clone to allow it.
		if _, err := git(source, "push", "-q", "--no-verify", out, refs[b]+":refs/heads/"+b); err != nil {
			return err
		}
	}
	if _, err := git(out, "config", "http.receivepack", "true"); err != nil {
		return err
	}
	_, err := git(out, "update-server-info")
	return err
}

// mirrorRefs lists a mirror's refs, NAME COMMIT a line.
func mirrorRefs(dir string) (map[string]string, error) {
	out, err := git(dir, "for-each-ref", "--format=%(refname) %(objectname)")
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if name, id, ok := strings.Cut(l, " "); ok {
			refs[name] = id
		}
	}
	return refs, nil
}

// cutLibrary makes at out a copy of a memory library (a git repository)
// as it stood at a time: its last commit not after it, with no history
// after, and any note whose own time of writing is after it taken out
// (a later entry, a replacement, an addition: each is a note of its own).
// It returns the commit cut at and the notes taken out.
func cutLibrary(library string, at time.Time, out string) (string, []string, error) {
	if _, err := os.Stat(out); err == nil {
		return "", nil, fmt.Errorf("%s is there already", out)
	}
	head, err := git(library, "rev-parse", "--verify", "HEAD")
	if err != nil || head == "" {
		return "", nil, fmt.Errorf("%s is not a library with commits", library)
	}
	commit, err := git(library, "rev-list", "-1", "--first-parent", "--before="+at.UTC().Format(time.RFC3339), "HEAD")
	if err != nil {
		return "", nil, err
	}
	if _, err := git(filepath.Dir(out), "init", "-q", "-b", "main", out); err != nil {
		return "", nil, err
	}
	if commit == "" {
		// Nothing was written by then: an empty library.
		return "", nil, nil
	}
	if _, err := git(library, "push", "-q", "--no-verify", out, commit+":refs/heads/cut"); err != nil {
		return "", nil, err
	}
	if _, err := git(out, "reset", "-q", "--hard", "cut"); err != nil {
		return "", nil, err
	}
	if _, err := git(out, "branch", "-q", "-D", "cut"); err != nil {
		return "", nil, err
	}
	later, err := notesAfter(out, at)
	if err != nil {
		return "", nil, err
	}
	if len(later) > 0 {
		args := append([]string{"rm", "-q", "--"}, later...)
		if _, err := git(out, args...); err != nil {
			return "", nil, err
		}
	}
	// One commit of what was there, with no history: a note taken out is
	// not in the copy's past either.
	for _, step := range [][]string{
		{"checkout", "-q", "--orphan", "cut-at"},
		{"-c", "user.name=bench", "-c", "user.email=bench@localhost", "commit", "-q", "--allow-empty", "-m",
			"the library as it stood at " + at.UTC().Format(time.RFC3339)},
		{"branch", "-q", "-D", "main"},
		{"branch", "-q", "-m", "main"},
		{"reflog", "expire", "--expire=now", "--all"},
		{"gc", "-q", "--prune=now"},
	} {
		if _, err := git(out, step...); err != nil {
			return "", nil, err
		}
	}
	return commit, later, nil
}

// notesAfter lists the notes (markdown with a `created:` line in its
// front matter) written after a time.
func notesAfter(dir string, at time.Time) ([]string, error) {
	var later []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".md") {
			return nil
		}
		if t, ok := createdOf(p); ok && t.After(at) {
			rel, _ := filepath.Rel(dir, p)
			later = append(later, rel)
		}
		return nil
	})
	sort.Strings(later)
	return later, err
}

func createdOf(path string) (time.Time, bool) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		l := sc.Text()
		n++
		if n == 1 && l != "---" {
			return time.Time{}, false
		}
		if n > 1 && l == "---" {
			return time.Time{}, false
		}
		if v, ok := strings.CutPrefix(l, "created:"); ok {
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05.999999999 -0700 MST"} {
				if t, err := time.Parse(layout, v); err == nil {
					return t, true
				}
			}
			// A day alone: as late as it may be, so a note of the cut's
			// own day is not taken for earlier.
			if t, err := time.Parse("2006-01-02", v); err == nil {
				return t.Add(24*time.Hour - time.Second), true
			}
			return time.Time{}, false
		}
	}
	return time.Time{}, false
}
