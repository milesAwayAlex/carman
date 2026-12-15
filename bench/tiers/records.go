package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// Task is one task of the dispatcher's records, as `dispatcher task list
// --json` and `dispatcher task show ID --json` print it: only the fields
// the selector reads.
type Task struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Brief     string    `json:"brief"`
	Done      string    `json:"done"`
	State     string    `json:"state"`
	Settled   string    `json:"settled"`
	TierAsked string    `json:"tier_asked"`
	Model     string    `json:"model"`
	Effort    string    `json:"effort"`
	Budget    int64     `json:"budget"`
	Usage     int64     `json:"usage"`
	Created   time.Time `json:"created"`
	Finished  time.Time `json:"finished"`
	Parent    string    `json:"parent"`
	Scope     string    `json:"scope"`
	Decision  bool      `json:"decision"`
	Result    *struct {
		First  string `json:"first"`
		Report string `json:"report"`
	} `json:"result"`
	Latest *struct {
		Profile struct {
			Scope string `json:"scope"`
		} `json:"profile"`
	} `json:"latest"`
	Children []Task `json:"children"`
}

// result is the task's result as one text: its first line and its report.
func (t Task) result() string {
	if t.Result == nil {
		return ""
	}
	if t.Result.Report == "" {
		return t.Result.First
	}
	return t.Result.First + "\n\n" + t.Result.Report
}

// scope is the repository the task's memory was about: its own, else the
// one its session was given (the agent's, or its parent's).
func (t Task) scope() string {
	if t.Scope != "" {
		return t.Scope
	}
	if t.Latest != nil {
		return t.Latest.Profile.Scope
	}
	return ""
}

// loadRecords reads the dispatcher's tasks from a file (`-` for standard
// input): a list of trees as `task list --json` prints, a single task as
// `task show --json` prints, or one task a line. Each task is listed once,
// children after their parent, in the order of their ids.
func loadRecords(path string) ([]Task, error) {
	var b []byte
	var err error
	if path == "-" {
		b, err = readAll(os.Stdin)
	} else {
		b, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, err
	}
	return parseRecords(b)
}

func readAll(f *os.File) ([]byte, error) {
	var buf bytes.Buffer
	_, err := buf.ReadFrom(f)
	return buf.Bytes(), err
}

func parseRecords(b []byte) ([]Task, error) {
	b = bytes.TrimSpace(b)
	var roots []Task
	switch {
	case len(b) == 0:
	case b[0] == '[':
		if err := json.Unmarshal(b, &roots); err != nil {
			return nil, fmt.Errorf("records: %w", err)
		}
	default:
		dec := json.NewDecoder(bytes.NewReader(b))
		for dec.More() {
			var t Task
			if err := dec.Decode(&t); err != nil {
				return nil, fmt.Errorf("records: %w", err)
			}
			roots = append(roots, t)
		}
	}
	seen := map[string]bool{}
	var out []Task
	var walk func(t Task)
	walk = func(t Task) {
		kids := t.Children
		t.Children = nil
		if t.ID != "" && !seen[t.ID] {
			seen[t.ID] = true
			out = append(out, t)
		}
		for _, k := range kids {
			walk(k)
		}
	}
	for _, r := range roots {
		walk(r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// git runs git in a directory and returns what it printed, trimmed.
func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// Repo is a clone of a case's repository, which the selector and the cuts
// read and never write.
type Repo struct {
	Name string // HOST/OWNER/NAME
	Dir  string
	main string // the default branch's ref in the clone
}

func openRepo(name, dir string) (*Repo, error) {
	r := &Repo{Name: name, Dir: dir}
	for _, ref := range []string{"refs/remotes/origin/HEAD", "refs/remotes/origin/main", "refs/remotes/origin/master", "refs/heads/main", "refs/heads/master"} {
		if full, err := git(dir, "rev-parse", "--verify", "--quiet", "--symbolic-full-name", ref); err == nil && full != "" {
			r.main = full
			break
		}
	}
	if r.main == "" {
		return nil, fmt.Errorf("%s: no default branch in %s", name, dir)
	}
	return r, nil
}

// DefaultBranch is the default branch's short name (main).
func (r *Repo) DefaultBranch() string {
	s := r.main
	for _, p := range []string{"refs/remotes/origin/", "refs/heads/"} {
		s = strings.TrimPrefix(s, p)
	}
	if s == "HEAD" {
		return "main"
	}
	return s
}

// lastBefore is the last commit on a line of first parents from tip whose
// committer date is not after t, or "" where there is none.
func (r *Repo) lastBefore(tip string, t time.Time) string {
	out, err := git(r.Dir, "rev-list", "-1", "--first-parent", "--before="+t.UTC().Format(time.RFC3339), tip)
	if err != nil {
		return ""
	}
	return out
}

// commit resolves a name to a commit's full id, or "".
func (r *Repo) commit(name string) string {
	out, err := git(r.Dir, "rev-parse", "--verify", "--quiet", name+"^{commit}")
	if err != nil {
		return ""
	}
	return out
}

// when is a commit's committer date.
func (r *Repo) when(commit string) time.Time {
	out, err := git(r.Dir, "show", "-s", "--format=%cI", commit)
	if err != nil {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339, out)
	return t
}

func (r *Repo) isAncestor(a, b string) bool {
	_, err := git(r.Dir, "merge-base", "--is-ancestor", a, b)
	return err == nil
}

// branchTip is where a branch ended: its remote ref where the clone has
// one, else the second parent of the merge on the default branch that
// says it merged it ("Merge BRANCH: ..." or "Merge branch 'BRANCH'").
func (r *Repo) branchTip(branch string) string {
	if c := r.commit("refs/remotes/origin/" + branch); c != "" {
		return c
	}
	if c := r.commit("refs/heads/" + branch); c != "" && "refs/heads/"+branch != r.main {
		return c
	}
	out, err := git(r.Dir, "log", "--first-parent", "--merges", "--format=%H %P%x09%s", r.main)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		ids, subject, _ := strings.Cut(line, "\t")
		f := strings.Fields(ids)
		if len(f) < 3 {
			continue
		}
		if strings.HasPrefix(subject, "Merge "+branch+":") || strings.HasPrefix(subject, "Merge "+branch+" ") ||
			subject == "Merge "+branch || strings.HasPrefix(subject, "Merge branch '"+branch+"'") {
			return f[2]
		}
	}
	return ""
}

// fileAt says whether a path exists in a commit.
func (r *Repo) fileAt(commit, path string) bool {
	_, err := git(r.Dir, "cat-file", "-e", commit+":"+path)
	return err == nil
}

// lsTree lists the paths under a directory in a commit.
func (r *Repo) lsTree(commit, dir string) []string {
	out, err := git(r.Dir, "ls-tree", "--name-only", commit, dir+"/")
	if err != nil || out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}
