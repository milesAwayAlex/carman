package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// M8 (ADR 0148, E2): what a run may see is cut at the task's time: the
// tree at its starting commit, and memory as it stood at its start.

func TestM8MirrorHoldsOnlyWhatWasThere(t *testing.T) {
	w := newWorld(t)
	review := withResult(task("t2030-0101-0000aaaa", "scoped", "Review: slice/feat", "Review slice/feat.", 1, 1), "x", reviewReport)
	_, runs, _, _ := selectCases([]Task{review}, w.cfg())
	c := runs[review.ID]
	out := filepath.Join(t.TempDir(), "app.git")
	if err := cutMirror(c, w.f.dir, out); err != nil {
		t.Fatal(err)
	}
	refs, err := mirrorRefs(out)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"refs/heads/main": w.c0, "refs/heads/slice/feat": w.f1}
	if !reflect.DeepEqual(refs, want) {
		t.Errorf("refs %v, want %v", refs, want)
	}
	for _, later := range []string{w.c1, w.f2, w.mergeFeat, w.n1, w.mergeNew} {
		if _, err := git(out, "cat-file", "-e", later+"^{commit}"); err == nil {
			t.Errorf("the mirror holds %s, made after the task", later)
		}
	}
	// No commit in it is after the task was made.
	dates, _ := git(out, "log", "--all", "--format=%cI")
	for _, d := range strings.Split(dates, "\n") {
		if tm, _ := time.Parse(time.RFC3339, d); tm.After(c.Created) {
			t.Errorf("a commit of %s in the mirror", d)
		}
	}
	// The run pushes its result there.
	clone := filepath.Join(t.TempDir(), "clone")
	if _, err := git(filepath.Dir(clone), "clone", "-q", out, clone); err != nil {
		t.Fatal(err)
	}
	if _, err := git(clone, "-c", "user.name=r", "-c", "user.email=r@localhost", "commit", "-q", "--allow-empty", "-m", "result"); err != nil {
		t.Fatal(err)
	}
	if _, err := git(clone, "push", "-q", "origin", "HEAD:refs/heads/slice/result"); err != nil {
		t.Errorf("the run cannot push its result: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "info", "refs")); err != nil {
		t.Errorf("the mirror is not ready to serve: %v", err)
	}
	if err := cutMirror(c, w.f.dir, out); err == nil {
		t.Errorf("a mirror was cut over another")
	}
}

func note(id string, created time.Time, text string) (string, string) {
	return "notes/" + created.Format("2006/01") + "/" + id + ".md",
		"---\nid: " + id + "\ncreated: " + created.Format(time.RFC3339) + "\n---\n" + text + "\n"
}

func TestM8LibraryCutAtTheTaskStart(t *testing.T) {
	lib := newRepo(t)
	p1, n1 := note("early", at(1), "written before")
	lib.commit(at(1), "early", map[string]string{p1: n1})
	// Committed before the cut, but the note says it was written after (a
	// clock's skew, or a note committed late): taken out too.
	p2, n2 := note("skewed", at(3), "says it is later")
	lib.commit(at(2), "skewed", map[string]string{p2: n2})
	// After the cut: a new note, and one written in the place of the early
	// one (a replacement is a note of its own), and an addition to it.
	p3, n3 := note("later", at(4), "written after")
	p4, n4 := note("replaces-early", at(4), "replaces: early")
	p5, n5 := note("adds-to-early", at(5), "adds to: early")
	lib.commit(at(4), "later", map[string]string{p3: n3, p4: n4})
	lib.commit(at(5), "addition", map[string]string{p5: n5})

	out := filepath.Join(t.TempDir(), "library")
	commit, later, err := cutLibrary(lib.dir, at(2).Add(30*time.Minute), out)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(later, []string{p2}) {
		t.Errorf("taken out by their own time: %v", later)
	}
	var have []string
	filepath.WalkDir(out, func(p string, d os.DirEntry, err error) error {
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(out, p)
			have = append(have, rel)
		}
		return nil
	})
	if !reflect.DeepEqual(have, []string{p1}) {
		t.Errorf("the cut library holds %v, want only %s", have, p1)
	}
	// Its history ends at the cut: nothing written after is in it.
	if _, err := git(out, "cat-file", "-e", commit); err != nil {
		t.Errorf("the commit cut at is not there")
	}
	log, _ := git(out, "log", "--all", "--format=%s")
	if strings.Contains(log, "later") || strings.Contains(log, "addition") {
		t.Errorf("the cut library's history goes past the cut: %s", log)
	}
	if out, _ := exec.Command("git", "-C", out, "rev-list", "--all", "--objects").Output(); strings.Contains(string(out), "replaces-early") {
		t.Errorf("an object written after the cut is in the copy")
	}
	// A time before anything was written: an empty library.
	empty := filepath.Join(t.TempDir(), "empty")
	if c, _, err := cutLibrary(lib.dir, at(0), empty); err != nil || c != "" {
		t.Errorf("before the first note: %q, %v", c, err)
	}
	if err := cutMirror(RunCase{}, lib.dir, out); err == nil {
		t.Errorf("a cut over another was allowed")
	}
}
