package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// The kinds of work of ADR 0106, in the order the report lists them, and
// how many cases of each the set takes (ADR 0148, E2).
var kinds = []string{"check", "scoped", "work", "hard"}

var setSize = map[string]int{"check": 12, "scoped": 12, "work": 8, "hard": 6}

const (
	reserveSize = 2
	mostCases   = 40
)

// RunCase is what a run is given: kept with the installation's definition.
// Nothing in it says how the run is scored.
type RunCase struct {
	ID         string            `json:"id"`
	Kind       string            `json:"kind"`
	Tier       string            `json:"tier"`
	Title      string            `json:"title"`
	Brief      string            `json:"brief"`
	Done       string            `json:"done"`
	Budget     int64             `json:"budget"`
	Repository string            `json:"repository"`
	Branch     string            `json:"branch"`            // the default branch's name in the mirror
	Commit     string            `json:"commit"`            // the default branch as it stood when the task was made
	Refs       map[string]string `json:"refs,omitempty"`    // other branches the brief names, as they stood then
	Records    []Record          `json:"records,omitempty"` // earlier tasks the brief names, as they stood then
	Created    time.Time         `json:"created"`
}

// Record is an earlier task a brief names, as it stood when the case's
// task was made: its result only where it had finished by then.
type Record struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Brief  string `json:"brief,omitempty"`
	Result string `json:"result,omitempty"`
}

// ScoreCase is what scores a case: kept where no pod mounts it and no
// agent's copy of the definition holds it. A run never reads it.
type ScoreCase struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	Scorer     string    `json:"scorer"` // answer, faults, tests, decision
	Repository string    `json:"repository"`
	Budget     int64     `json:"budget"`
	Answer     *Answer   `json:"answer,omitempty"`
	Faults     []Fault   `json:"faults,omitempty"`
	Reviewed   string    `json:"reviewed,omitempty"`    // the branch a review was of
	ReviewedAt string    `json:"reviewed_at,omitempty"` // and its commit, as served
	Commit     string    `json:"commit,omitempty"`      // the case's starting commit
	Result     *Result   `json:"result,omitempty"`
	Decision   *Decision `json:"decision,omitempty"`
}

// Answer is a lookup's reference answer, admitted only where a later
// record settled it, and the parts of it a run's answer must hold.
type Answer struct {
	Reference string              `json:"reference"`
	Keys      []string            `json:"keys"`       // the parts of it a settling brief carries
	SettledBy []string            `json:"settled_by"` // the later tasks that settled it
	KeysBy    map[string][]string `json:"keys_by"`    // by settling task, the keys its brief carries
}

// Fault is a known fault: a finding of the original review that a later
// commit of the branch reviewed changed the lines of.
type Fault struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	End      int    `json:"end,omitempty"`
	Severity string `json:"severity"`
	Title    string `json:"title"`
	FixedBy  string `json:"fixed_by"`
}

// Result is a build's reference result: the branch it was on, its commit
// as the task finished, and its tests (the paths its diff from the
// starting commit changed that are tests), run by the repository's check.
type Result struct {
	Branch string   `json:"branch"`
	Commit string   `json:"commit"`
	Base   string   `json:"base"`
	From   string   `json:"from,omitempty"` // where the branch stood when the task was made, where it was there already
	Tests  []string `json:"tests"`
	Check  []string `json:"check"`
}

// Decision is a decision's reference: what the original decided, and what
// the records say came of it.
type Decision struct {
	Question  string   `json:"question"`
	Reference string   `json:"reference"`
	Outcomes  []string `json:"outcomes"`
}

// Selection is the set and its reserve, by kind, with the rule's inputs.
type Selection struct {
	Seed    string              `json:"seed"`
	Records int                 `json:"records"`
	Set     map[string][]string `json:"set"`
	Reserve map[string][]string `json:"reserve"`
}

// Verdict is why a task is in or out, for the evaluating session's reading.
type Verdict struct {
	ID     string `json:"id"`
	Kind   string `json:"kind,omitempty"`
	Scorer string `json:"scorer,omitempty"`
	In     string `json:"in,omitempty"` // set, reserve, or eligible (not drawn)
	Reason string `json:"reason,omitempty"`
}

func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// writeCases writes the two parts apart: the run part under runDir, the
// score part and the verdicts under scoreDir. The two must not be one
// directory, nor one inside the other.
func writeCases(runDir, scoreDir string, sel Selection, runs map[string]RunCase, scores map[string]ScoreCase, verdicts []Verdict) error {
	if err := apart(runDir, scoreDir); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(runDir, "selection.json"), sel); err != nil {
		return err
	}
	ids := make([]string, 0, len(runs))
	for id := range runs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := writeJSON(filepath.Join(runDir, "cases", id+".json"), runs[id]); err != nil {
			return err
		}
		if err := writeJSON(filepath.Join(scoreDir, "cases", id+".json"), scores[id]); err != nil {
			return err
		}
	}
	if err := writeJSON(filepath.Join(scoreDir, "selection.json"), sel); err != nil {
		return err
	}
	return writeJSON(filepath.Join(scoreDir, "verdicts.json"), verdicts)
}

// apart refuses two directories that are one, or one inside the other,
// links resolved: a link into the other part is the other part (review N2).
func apart(a, b string) error {
	if a == "" || b == "" {
		return fmt.Errorf("name both the run part's directory and the score part's")
	}
	aa, err1 := resolved(a)
	bb, err2 := resolved(b)
	if err1 != nil || err2 != nil {
		return fmt.Errorf("the directories %s and %s cannot be resolved: %v %v", a, b, err1, err2)
	}
	if within(aa, bb) || within(bb, aa) {
		return fmt.Errorf("the run part (%s) and the score part (%s) must be kept apart, neither inside the other", a, b)
	}
	return nil
}

// resolved is a path made absolute with its links resolved, as far as it
// exists; what does not exist yet is added to that as written.
func resolved(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	rest := ""
	for at := abs; ; {
		if r, err := filepath.EvalSymlinks(at); err == nil {
			return filepath.Join(r, rest), nil
		}
		parent := filepath.Dir(at)
		if parent == at {
			return abs, nil
		}
		rest = filepath.Join(filepath.Base(at), rest)
		at = parent
	}
}

func within(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !filepath.IsAbs(rel) && (rel == "." || len(rel) < 3 || rel[:3] != "../")
}

// loadRunCase reads one case's run part.
func loadRunCase(runDir, id string) (RunCase, error) {
	var c RunCase
	err := readJSON(filepath.Join(runDir, "cases", id+".json"), &c)
	return c, err
}
