package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strings"
)

// A build case's check is fair only where a run that starts where the
// original did, told only the brief, can pass it (E3 stage 1: three of
// eight checks asked for other slices' work, two for names the reference
// chose). These read the reference's range and its tests with git alone;
// the control at score time (`ownDiff`, the reference's own change laid
// on the start) runs the check.

// mergesIn are the merge commits between the start and the reference:
// each brings work of another branch (main taken in, another slice) that
// a run from the start does not have.
func mergesIn(repo *Repo, start, ref string) []string {
	out, err := git(repo.Dir, "rev-list", "--merges", start+".."+ref)
	if err != nil || out == "" {
		return nil
	}
	return strings.Fields(out)
}

// ownChange is the reference's own change laid on the start: the tree of
// a three-way merge of the reference onto the start, with their merge
// base as the base (the start itself where the reference goes on from
// it; where the branch began at an older main, only what the branch
// changed). "" and a reason where it does not apply cleanly. The tree's
// objects are written to the repository in dir, or with scratch to a
// directory of their own that is removed after (the selector's clone is
// read, never written).
func ownChange(dir, start, ref string, scratch bool) (string, string, error) {
	mb, err := git(dir, "merge-base", start, ref)
	if err != nil || mb == "" {
		return "", "the start and the reference have no common commit", nil
	}
	args := []string{"-C", dir, "merge-tree", "--write-tree", "--no-messages", "--merge-base=" + mb, start, ref}
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	if scratch {
		objects, err := git(dir, "rev-parse", "--path-format=absolute", "--git-path", "objects")
		if err != nil {
			return "", "", err
		}
		tmp, err := os.MkdirTemp("", "own-change-")
		if err != nil {
			return "", "", err
		}
		defer os.RemoveAll(tmp)
		cmd.Env = append(cmd.Env, "GIT_OBJECT_DIRECTORY="+tmp, "GIT_ALTERNATE_OBJECT_DIRECTORIES="+objects)
	}
	out, err := cmd.Output()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return "", "the reference's own change does not apply at the start without conflicts", nil
	case err != nil:
		return "", "", fmt.Errorf("git merge-tree: %v", err)
	}
	tree, _, _ := strings.Cut(string(out), "\n")
	return strings.TrimSpace(tree), "", nil
}

// boundNames are what the reference's tests name that only the reference
// made and the brief does not tell: an identifier declared in a Go file
// the reference changed and not declared in that package at the start,
// which a test file laid over uses (and does not declare itself); and a
// file the reference added that a test laid over names by its path (or,
// beside it, by its name). A run would have to choose the same name to
// pass. A name the brief or its done criterion says is told.
func boundNames(repo *Repo, start, ref string, tests []string, told string) []string {
	mb, err := git(repo.Dir, "merge-base", start, ref)
	if err != nil || mb == "" {
		return nil
	}
	diff, err := git(repo.Dir, "diff", "--name-status", "--no-renames", mb, ref)
	if err != nil {
		return nil
	}
	overlaid := map[string]bool{}
	for _, p := range tests {
		overlaid[p] = true
	}
	var changedGo, added []string
	for _, l := range strings.Split(diff, "\n") {
		st, p, ok := strings.Cut(l, "\t")
		if !ok || st == "D" || overlaid[p] {
			continue
		}
		if strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
			changedGo = append(changedGo, p)
		}
		if st == "A" {
			added = append(added, p)
		}
	}
	// Names the reference declared in the packages it changed, less those
	// the start already declares there.
	fresh := map[string]bool{}
	dirs := map[string]bool{}
	for _, p := range changedGo {
		dirs[path.Dir(p)] = true
		for n := range goDecls(repo, ref, p) {
			fresh[n] = true
		}
	}
	for d := range dirs {
		for _, p := range repo.lsTree(start, d) {
			if path.Dir(p) == d && strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
				for n := range goDecls(repo, start, p) {
					delete(fresh, n)
				}
			}
		}
	}
	tellsWord := func(w string) bool {
		return regexp.MustCompile(`\b` + regexp.QuoteMeta(w) + `\b`).MatchString(told)
	}
	bound := map[string]bool{}
	for _, p := range tests {
		src, err := git(repo.Dir, "show", ref+":"+p)
		if err != nil {
			continue
		}
		if strings.HasSuffix(p, ".go") {
			for _, n := range goUses(src) {
				if fresh[n] && !tellsWord(n) {
					bound[n] = true
				}
			}
		}
		for _, a := range added {
			name := path.Base(a)
			named := strings.Contains(src, a) ||
				(path.Dir(a) == path.Dir(p) && regexp.MustCompile(`["'/\s]`+regexp.QuoteMeta(name)+`\b`).MatchString(src))
			if named && !strings.Contains(told, a) && !tellsWord(name) {
				bound[a] = true
			}
		}
	}
	out := make([]string, 0, len(bound))
	for n := range bound {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// goDecls are the names a Go file declares at its top level, with its
// types' fields and methods and its interfaces' methods.
func goDecls(repo *Repo, commit, p string) map[string]bool {
	src, err := git(repo.Dir, "show", commit+":"+p)
	if err != nil {
		return nil
	}
	f, err := parser.ParseFile(token.NewFileSet(), p, src, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	out := map[string]bool{}
	add := func(ids ...*ast.Ident) {
		for _, id := range ids {
			if id != nil && id.Name != "_" {
				out[id.Name] = true
			}
		}
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			add(d.Name)
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.ValueSpec:
					add(s.Names...)
				case *ast.TypeSpec:
					add(s.Name)
				}
			}
		}
	}
	// Fields and methods of every struct and interface in the file.
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.StructType:
			for _, fl := range n.Fields.List {
				add(fl.Names...)
			}
		case *ast.InterfaceType:
			for _, fl := range n.Methods.List {
				add(fl.Names...)
			}
		}
		return true
	})
	return out
}

// goUses are the names a Go test file uses that it does not declare: the
// identifiers the parser could not resolve within the file (a package's
// other files', the universe's, an import's) and every selector's name
// (a field, a method, a package's member), less its imports' names.
func goUses(src string) []string {
	f, err := parser.ParseFile(token.NewFileSet(), "x_test.go", src, 0)
	if err != nil {
		return nil
	}
	imports := map[string]bool{}
	for _, im := range f.Imports {
		if im.Name != nil {
			imports[im.Name.Name] = true
		} else {
			imports[path.Base(strings.Trim(im.Path.Value, `"`))] = true
		}
	}
	seen := map[string]bool{}
	var out []string
	use := func(id *ast.Ident) {
		if id == nil || id.Name == "_" || imports[id.Name] || seen[id.Name] {
			return
		}
		seen[id.Name] = true
		out = append(out, id.Name)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			use(n.Sel)
		case *ast.Ident:
			if n.Obj == nil { //nolint:staticcheck // the parser's own resolution is what is wanted
				use(n)
			}
		}
		return true
	})
	// What the file declares at its top level is its own.
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				delete(seen, d.Name.Name)
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.ValueSpec:
					for _, n := range s.Names {
						delete(seen, n.Name)
					}
				case *ast.TypeSpec:
					delete(seen, s.Name.Name)
				}
			}
		}
	}
	kept := out[:0]
	for _, n := range out {
		if seen[n] {
			kept = append(kept, n)
		}
	}
	return kept
}
