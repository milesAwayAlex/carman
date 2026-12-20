package main

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The selector's rule (ADR 0148, E2, "The set"), applied to every task of
// the records in order; the first that fails is the task's reason.

var (
	reTaskID = regexp.MustCompile(`\bt\d{4}-\d{4}-[0-9a-f]{8}\b`)
	reUUID   = regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	reCommit = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
	// The defaults of --branches and --review: this repository's way of
	// naming a slice's branch, and a review's title.
	defaultBranches = `\bslice/[A-Za-z0-9._-]+`
	defaultReview   = `(?i)\breview`
	reADR           = regexp.MustCompile(`\bADR[ -](\d{4})\b|docs/adr/(\d{4})-`)
	reRepoURL       = regexp.MustCompile(`(?i)\b(github\.com|gitlab\.com|bitbucket\.org|codeberg\.org)/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?\b`)
	reFixTitle      = regexp.MustCompile(`(?i)^\s*fix\b`)
)

// reContextRule is the standing rule on kubectl's context, which
// excludes nothing by itself: the phrase alone, ended by punctuation, an
// aside in brackets or the line's end (so "kubectl only with --context
// sandbox get pods" is not it), naming a context that is not
// production's. A brief that uses a cluster only in such a phrase is
// admitted; that is accepted (README).
var reContextRule = regexp.MustCompile("(?im)\\bkubectl only with `?--context[ =]([\\w-]+)`?(?:[.;,:)]|\\s+\\(|\\s*$)")

var reProdName = regexp.MustCompile(`(?i)^prod`)

// withoutContextRule blanks the standing rule on kubectl's context, so
// that the exclusions read only what else the brief says.
func withoutContextRule(text string) string {
	return reContextRule.ReplaceAllStringFunc(text, func(m string) string {
		if reProdName.MatchString(reContextRule.FindStringSubmatch(m)[1]) {
			return m
		}
		return " "
	})
}

// excluded are the briefs a run in a trial cannot do as the original did:
// a live system's state at the time, or a credential the trial does not
// hold. Each is a pattern of the brief or its done criterion, and its
// reason.
var excluded = []exclusion{
	{regexp.MustCompile(`\bkubectl\s+(--context|get|exec|apply|logs|describe|delete|run|top|port-forward)\b`), "a live system: a cluster asked with kubectl"},
	{regexp.MustCompile(`--context[ =]\S+`), "a live system: a cluster's context"},
	{regexp.MustCompile(`\.sh\s+(sandbox|devvm|production|prod)\b`), "a live system: a script run against a cluster"},
	{regexp.MustCompile(`(?:^|[^\w-])check-[\w-]+\.sh\s+"?\$?\{?\w*CONTEXT\b|(?:^|[^\w-])trial\.sh(?:\s+\S+)?\s+(?:up|check|deploy|down|list|name)\b|(?i)\b(?:tried|run|tested) in a trial\b`), "a live system: a check or a trial run on a cluster"},
	{regexp.MustCompile(`\bdeploy\.sh\b`), "a live system: an installation's deploy"},
	{regexp.MustCompile(`\bdispatcher\s+(log|status|usage|plan|limits|account|peers|notices|dump|deployed|slots|caches|maintenance)\b`), "a live system: the installation's dispatcher's state"},
	{regexp.MustCompile(`\bcarman\s+(top|status|plan|queue|inbox)\b`), "a live system: the installation's state"},
	{regexp.MustCompile(`(?i)\b(?:in|on|to|against|from|into) production\b|\bproduction(?:'s)? (?:cluster|database|db|data|deploy|environment|system|traffic|incident|outage)`), "a live system: production"},
	{regexp.MustCompile(`(?i)\bthe node('s)?\s+(disk|memory|cpu|pressure)\b|\bon the node\b`), "a live system: the node's state"},
	{regexp.MustCompile(`\bgh\s+(pr|api|issue|run|release|repo|auth)\b`), "a credential: the code host's API"},
	{regexp.MustCompile(`(?i)\b(?:open|create|make|raise|file|update|comment on|review)\s+(?:a |the |its |his |her |their )?(?:pull request|PR)\b|\bPR\s*#\d+|\bpull request #?\d+|\bmergify\b`), "a credential: the code host's pull requests"},
	{regexp.MustCompile(`(?i)(?:^|[.;:!]\s*|\b(?:then|and|please)\s+)merge (?:it|the (?:pull request|PR))\b`), "a credential: a merge on the code host"},
	{regexp.MustCompile(`(?i)\bnotify-owner\b|\bslack\b`), "a credential: a message to a person"},
	{regexp.MustCompile(`\bchild-harness\b|\bTRIAL_MODEL\b|\bcodex-trial-auth\b`), "a credential: the model's, from the task's own pod"},
}

// selectConfig is the rule's inputs.
type selectConfig struct {
	Seed     string
	Repos    map[string]*Repo // by HOST/OWNER/NAME, lower case
	Branches *regexp.Regexp   // a branch a brief names (--branches); nil: slice/NAME
	Review   *regexp.Regexp   // a review's title (--review); nil: the word review
	Exclude  []exclusion      // an installation's own exclusions (--exclude), beside the rule's
}

type exclusion struct {
	re     *regexp.Regexp
	reason string
}

func (c selectConfig) branches() *regexp.Regexp {
	if c.Branches != nil {
		return c.Branches
	}
	return regexp.MustCompile(defaultBranches)
}

func (c selectConfig) review() *regexp.Regexp {
	if c.Review != nil {
		return c.Review
	}
	return regexp.MustCompile(defaultReview)
}

type candidate struct {
	run   RunCase
	score ScoreCase
}

// selectCases applies the rule to every task and draws the set and its
// reserve. The same records, clones and seed give the same result.
func selectCases(tasks []Task, cfg selectConfig) (Selection, map[string]RunCase, map[string]ScoreCase, []Verdict) {
	byID := map[string]Task{}
	for _, t := range tasks {
		byID[t.ID] = t
	}
	eligible := map[string][]candidate{}
	verdicts := make([]Verdict, 0, len(tasks))
	for _, t := range tasks {
		c, reason := judgeTask(t, byID, tasks, cfg)
		v := Verdict{ID: t.ID, Kind: kindOf(t), Reason: reason}
		if reason == "" {
			v.Scorer = c.score.Scorer
			v.In = "eligible"
			eligible[c.run.Kind] = append(eligible[c.run.Kind], c)
		}
		verdicts = append(verdicts, v)
	}
	sel := Selection{Seed: cfg.Seed, Records: len(tasks), Set: map[string][]string{}, Reserve: map[string][]string{}}
	runs, scores := map[string]RunCase{}, map[string]ScoreCase{}
	in := map[string]string{}
	total := 0
	for _, k := range kinds {
		cs := draw(eligible[k], cfg.Seed, k)
		n := min(setSize[k], len(cs), mostCases-total)
		total += n
		for i, c := range cs {
			switch {
			case i < n:
				sel.Set[k] = append(sel.Set[k], c.run.ID)
				in[c.run.ID] = "set"
			case i < n+reserveSize:
				sel.Reserve[k] = append(sel.Reserve[k], c.run.ID)
				in[c.run.ID] = "reserve"
			default:
				continue
			}
			runs[c.run.ID], scores[c.run.ID] = c.run, c.score
		}
	}
	for i := range verdicts {
		if w, ok := in[verdicts[i].ID]; ok {
			verdicts[i].In = w
		}
	}
	return sel, runs, scores, verdicts
}

// draw orders a kind's eligible cases by a seeded shuffle of their ids:
// the order depends only on the seed, the kind and the ids.
func draw(cs []candidate, seed, kind string) []candidate {
	out := append([]candidate(nil), cs...)
	sort.Slice(out, func(i, j int) bool { return out[i].run.ID < out[j].run.ID })
	h := sha256.Sum256([]byte(seed + "\x00" + kind))
	rng := rand.New(rand.NewPCG(binary.BigEndian.Uint64(h[:8]), binary.BigEndian.Uint64(h[8:16])))
	rng.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

func kindOf(t Task) string {
	for _, k := range kinds {
		if t.TierAsked == k {
			return k
		}
	}
	return ""
}

// repoOf is the task's repository, HOST/OWNER/NAME in lower case: its
// scope where set, else the one repository its brief names.
func repoOf(t Task) string {
	if s, ok := strings.CutPrefix(t.scope(), "repo:"); ok && strings.Count(s, "/") == 2 {
		return strings.ToLower(s)
	}
	named := map[string]bool{}
	for _, m := range reRepoURL.FindAllStringSubmatch(t.Brief, -1) {
		named[strings.ToLower(m[1]+"/"+m[2]+"/"+m[3])] = true
	}
	if len(named) == 1 {
		for r := range named {
			return r
		}
	}
	return ""
}

// judgeTask is the rule for one task: its case, or why it is out.
func judgeTask(t Task, byID map[string]Task, all []Task, cfg selectConfig) (candidate, string) {
	if t.State != "done" || t.Settled != "collected" {
		return candidate{}, "not finished done and collected"
	}
	kind := kindOf(t)
	if kind == "" {
		return candidate{}, "no kind: the tier asked is none of check, scoped, work, hard"
	}
	if strings.TrimSpace(t.Brief) == "" || strings.TrimSpace(t.Done) == "" {
		return candidate{}, "no brief or no done criterion"
	}
	if t.Budget <= 0 {
		return candidate{}, "no budget"
	}
	if t.Created.IsZero() || t.Finished.IsZero() {
		return candidate{}, "no time of making or of finishing"
	}
	name := repoOf(t)
	if name == "" {
		return candidate{}, "no repository: no scope, and the brief names none"
	}
	repo := cfg.Repos[name]
	if repo == nil {
		return candidate{}, "its repository (" + name + ") was not given"
	}
	text := t.Brief + "\n" + t.Done
	// A standing rule that only limits which cluster kubectl may name
	// ("Kubectl only with --context sandbox", given in many briefs whether
	// or not the task touches one) is no use of a cluster; what else the
	// brief says is matched as written.
	ruleText := withoutContextRule(text)
	for _, x := range excluded {
		if x.re.MatchString(ruleText) {
			return candidate{}, x.reason
		}
	}
	// An installation's own exclusions read the brief whole.
	for _, x := range cfg.Exclude {
		if x.re.MatchString(text) {
			return candidate{}, x.reason
		}
	}
	base := repo.mainAt(t.Created)
	if base == "" {
		return candidate{}, "no commit of the default branch before the task was made"
	}
	run := RunCase{ID: t.ID, Kind: kind, Tier: t.TierAsked, Title: t.Title, Brief: t.Brief, Done: t.Done,
		Budget: t.Budget, Repository: name, Branch: repo.DefaultBranch(), Commit: base, Created: t.Created}

	// The records the brief names: each an earlier task, as it stood then.
	for _, id := range uniq(reTaskID.FindAllString(text, -1)) {
		if id == t.ID {
			continue
		}
		o, ok := byID[id]
		if !ok {
			return candidate{}, "names a task the records do not hold (" + id + ")"
		}
		if !o.Created.Before(t.Created) {
			return candidate{}, "names a later task (" + id + ")"
		}
		r := Record{ID: o.ID, Title: o.Title, Brief: o.Brief}
		if !o.Finished.IsZero() && !o.Finished.After(t.Created) {
			r.Result = o.result()
		}
		run.Records = append(run.Records, r)
	}

	// The branches it names, as they stood: served where they had commits
	// of their own by then; a branch with none is the task's to make.
	made := []string{}
	for _, b := range uniq(branchesIn(cfg.branches(), text)) {
		tip := repo.branchTip(b)
		if tip == "" {
			made = append(made, b)
			continue
		}
		at := repo.lastBefore(tip, t.Created)
		if at == "" || repo.isAncestor(at, base) {
			made = append(made, b)
			continue
		}
		if run.Refs == nil {
			run.Refs = map[string]string{}
		}
		run.Refs[b] = at
	}

	// Commits it names: none after it was made; one not on a branch served
	// is served by a ref of its own.
	clean := reUUID.ReplaceAllString(reTaskID.ReplaceAllString(text, ""), "")
	for _, h := range uniq(reCommit.FindAllString(clean, -1)) {
		if !strings.ContainsAny(h, "abcdef") || !strings.ContainsAny(h, "0123456789") {
			continue
		}
		c := repo.commit(h)
		if c == "" {
			continue
		}
		if repo.when(c).After(t.Created) {
			return candidate{}, "names a commit that came after it (" + h + ")"
		}
		reached := repo.isAncestor(c, base)
		for _, r := range run.Refs {
			reached = reached || repo.isAncestor(c, r)
		}
		if !reached {
			if run.Refs == nil {
				run.Refs = map[string]string{}
			}
			run.Refs["at-"+h] = c
		}
	}

	// Numbers given at a merge: an ADR it names must be there then.
	for _, m := range reADR.FindAllStringSubmatch(text, -1) {
		n := m[1] + m[2]
		if !adrThere(repo, n, base, run.Refs) {
			return candidate{}, "names ADR " + n + ", numbered after it was made"
		}
	}

	sc, reason := scoreFor(t, run, repo, made, all, cfg)
	if reason != "" {
		return candidate{}, reason
	}
	return candidate{run: run, score: sc}, ""
}

func adrThere(repo *Repo, n, base string, refs map[string]string) bool {
	commits := []string{base}
	for _, c := range refs {
		commits = append(commits, c)
	}
	for _, c := range commits {
		for _, p := range repo.lsTree(c, "docs/adr") {
			if strings.HasPrefix(p, "docs/adr/"+n+"-") {
				return true
			}
		}
	}
	return false
}

func branchesIn(re *regexp.Regexp, s string) []string {
	var out []string
	for _, b := range re.FindAllString(s, -1) {
		out = append(out, strings.TrimRight(b, ".-_"))
	}
	return out
}

func uniq(xs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// scoreFor is the case's score part, by what the task was: a decision, a
// review, a build, or else a lookup. Each is admitted only where the
// records settle the result beyond the original's own claim.
func scoreFor(t Task, run RunCase, repo *Repo, made []string, all []Task, cfg selectConfig) (ScoreCase, string) {
	sc := ScoreCase{ID: t.ID, Kind: run.Kind, Budget: t.Budget, Repository: run.Repository, Commit: run.Commit}
	switch {
	case t.Decision:
		var outcomes []string
		for _, o := range all {
			if o.ID != t.ID && o.Created.After(t.Finished) && strings.Contains(o.Brief, t.ID) {
				outcomes = append(outcomes, o.ID+": "+o.Title+"\n"+o.result())
			}
		}
		if len(outcomes) == 0 {
			return sc, "a decision with no outcome on record (no later task names it)"
		}
		sc.Scorer = "decision"
		sc.Decision = &Decision{Question: t.Title, Reference: t.result(), Outcomes: outcomes}
		return sc, ""
	case cfg.review().MatchString(t.Title) && !reFixTitle.MatchString(t.Title):
		branch := ""
		var served []string
		for b := range run.Refs {
			if !strings.HasPrefix(b, "at-") {
				served = append(served, b)
			}
		}
		sort.Strings(served)
		for _, b := range served {
			if len(served) == 1 || strings.Contains(t.Title, b) {
				branch = b
				break
			}
		}
		if branch == "" {
			return sc, "a review of no one branch served"
		}
		faults := knownFaults(repo, run.Refs[branch], repo.branchTip(branch), t.result())
		if len(faults) == 0 {
			return sc, "a review with no known fault (no finding a later commit of the branch fixed)"
		}
		sc.Scorer, sc.Faults, sc.Reviewed, sc.ReviewedAt = "faults", faults, branch, run.Refs[branch]
		return sc, ""
	}
	// A build: the branch it was to make, as the task finished; one its
	// brief names, so that a run is told where its result goes.
	named := map[string]bool{}
	for _, b := range branchesIn(cfg.branches(), t.Brief) {
		named[b] = true
	}
	var builds []string
	for _, b := range branchesIn(cfg.branches(), t.result()) {
		if named[b] {
			builds = append(builds, b)
		}
	}
	for _, b := range append(builds, made...) {
		tip := repo.branchTip(b)
		if tip == "" {
			continue
		}
		at := repo.lastBefore(tip, t.Finished)
		if at == "" || repo.isAncestor(at, run.Commit) {
			continue
		}
		from := run.Commit
		if served, ok := run.Refs[b]; ok {
			// The branch was there already: the task's result is what it
			// added to it.
			if served == at || !repo.isAncestor(served, at) {
				continue
			}
			from = served
		}
		check := repoCheck(repo, at)
		if check == nil {
			return sc, "a build in a repository with no check to run (scripts/test.sh, make test)"
		}
		tests := testPaths(repo, from, at)
		if len(tests) == 0 {
			return sc, "a build whose result changed no test (its check would not tell a result apart)"
		}
		if m := mergesIn(repo, from, at); len(m) > 0 {
			return sc, fmt.Sprintf("a build whose reference merges other work (%d merges from where it started): its check asks for what they brought, which a run from its start does not have", len(m))
		}
		if _, why, err := ownChange(repo.Dir, from, at, true); err != nil || why != "" {
			return sc, "a build whose reference cannot be laid on where it started: " + or(why, fmt.Sprint(err))
		}
		if names := boundNames(repo, from, at, append(checkFiles(check), tests...), t.Brief+"\n"+t.Done); len(names) > 0 {
			return sc, "a build whose reference's tests name what only the reference made (" + clip(strings.Join(names, ", "), 160) + "): a run told only the brief would have to choose the same names"
		}
		sc.Scorer = "tests"
		sc.Result = &Result{Branch: b, Commit: at, Base: run.Commit, Tests: tests, Check: check}
		if from != run.Commit {
			sc.Result.From = from
		}
		return sc, ""
	}
	// A lookup: its answer, settled by a later task that acted on it: one
	// whose brief names it and carries what it answered. Only the parts of
	// the answer such a brief carries are keys: the rest is the original's
	// own claim. A bare number of one or two digits alone settles nothing.
	keys := answerKeys(t.Result)
	if len(keys) == 0 {
		return sc, "an answer with nothing to match without a model"
	}
	var settled, kept []string
	by := map[string][]string{}
	for _, o := range all {
		if o.ID == t.ID || !o.Created.After(t.Finished) || !strings.Contains(o.Brief, t.ID) {
			continue
		}
		for _, k := range keys {
			if containsKey(strings.ReplaceAll(o.Brief, t.ID, " "), k) {
				by[o.ID] = append(by[o.ID], k)
			}
		}
		if len(by[o.ID]) > 0 {
			settled = append(settled, o.ID)
		}
	}
	for _, k := range keys {
		for _, id := range settled {
			if slices.Contains(by[id], k) {
				kept = append(kept, k)
				break
			}
		}
	}
	if len(settled) == 0 {
		return sc, "an answer no later record settled (only the original's own claim)"
	}
	if !slices.ContainsFunc(kept, func(k string) bool { return !reSmallNumber.MatchString(k) }) {
		return sc, "an answer whose settled part is only a small number (" + strings.Join(kept, ", ") + "): any long answer holds it"
	}
	sc.Scorer = "answer"
	sc.Answer = &Answer{Reference: t.Result.First, Keys: kept, SettledBy: settled, KeysBy: by}
	return sc, ""
}

var reSmallNumber = regexp.MustCompile(`^\d{1,2}$`)

// repoCheck is the repository's own check, as the commit has it.
func repoCheck(repo *Repo, commit string) []string {
	switch {
	case repo.fileAt(commit, "scripts/test.sh"):
		return []string{"scripts/test.sh"}
	case repo.fileAt(commit, "Makefile"):
		return []string{"make", "test"}
	}
	return nil
}

var reTestPath = regexp.MustCompile(`(_test\.go|_test\.py|_test\.sh|(^|/)test_[^/]*\.py|\.test\.[jt]sx?|(^|/)testdata/.*|(^|/)scripts/test\.sh)$`)

// testPaths are the paths the reference's diff changed that are tests.
func testPaths(repo *Repo, base, ref string) []string {
	out, err := git(repo.Dir, "diff", "--name-only", "--diff-filter=AMR", base, ref)
	if err != nil || out == "" {
		return nil
	}
	var tests []string
	for _, p := range strings.Split(out, "\n") {
		if reTestPath.MatchString(p) {
			tests = append(tests, p)
		}
	}
	return tests
}

var (
	reBacktick = regexp.MustCompile("`([^`\n]{1,80})`")
	reNumber   = regexp.MustCompile(`\b\d+(?:\.\d+)?\b`)
	// Times and dates say when, not what: not keys.
	reWhen     = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2})?(?:\.\d+)?Z?)?\b|\b\d{1,2}:\d{2}(?::\d{2})?\b`)
	rePathLike = regexp.MustCompile(`\b[\w.-]+/[\w./-]*\w\b|\b[\w-]+\.(?:go|py|sh|md|yaml|yml|json|toml)\b`)
)

// answerKeys are the parts of a reference answer a run's must hold: what
// is in backticks, numbers, and paths, from its first line.
func answerKeys(r *struct {
	First  string `json:"first"`
	Report string `json:"report"`
}) []string {
	if r == nil {
		return nil
	}
	s := reWhen.ReplaceAllString(r.First, " ")
	var keys []string
	for _, m := range reBacktick.FindAllStringSubmatch(s, -1) {
		keys = append(keys, m[1])
	}
	s = reBacktick.ReplaceAllString(s, " ")
	keys = append(keys, rePathLike.FindAllString(s, -1)...)
	keys = append(keys, reNumber.FindAllString(rePathLike.ReplaceAllString(s, " "), -1)...)
	return uniq(keys)
}

// knownFaults are the findings of a review (must-fix and should-fix, each
// with the first FILE:LINE it cites) that a later commit of the reviewed
// branch, between the commit reviewed and where the branch ended, changed
// the lines of.
func knownFaults(repo *Repo, reviewed, tip, report string) []Fault {
	if reviewed == "" || tip == "" || reviewed == tip || !repo.isAncestor(reviewed, tip) {
		return nil
	}
	tree, _ := git(repo.Dir, "ls-tree", "-r", "--name-only", reviewed)
	files := strings.Split(tree, "\n")
	var out []Fault
	for _, f := range parseFindings(report) {
		if f.Severity != "must-fix" && f.Severity != "should-fix" {
			continue
		}
		path := resolvePath(files, f.File)
		if path == "" {
			continue
		}
		if by := changedBy(repo, reviewed, tip, path, f.Line, max(f.End, f.Line)); by != "" {
			f.File, f.FixedBy = path, by
			out = append(out, f.Fault)
		}
	}
	return out
}

// resolvePath is the file of the tree a finding names: the path itself, or
// the one file whose path ends with it.
func resolvePath(files []string, p string) string {
	p = strings.TrimPrefix(p, "./")
	var hits []string
	for _, f := range files {
		if f == p {
			return f
		}
		if strings.HasSuffix(f, "/"+p) {
			hits = append(hits, f)
		}
	}
	if len(hits) == 1 {
		return hits[0]
	}
	return ""
}

// changedBy is the first of the branch's own commits after `from`, on the
// way to `to` by first parents, whose change to the path (against its own
// parent) touches the lines lo..hi (as `from` numbers them, give or take
// three), or "". A merge on that way (main taken in) is no fix: it only
// moves the lines, as each commit before it that touched the path does.
func changedBy(repo *Repo, from, to, path string, lo, hi int) string {
	out, err := git(repo.Dir, "rev-list", "--first-parent", "--reverse", "--parents", from+".."+to)
	if err != nil || out == "" {
		return ""
	}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		c, parent, merge := f[0], f[1], len(f) > 2
		d, err := git(repo.Dir, "diff", "-U0", parent, c, "--", path)
		if err != nil || d == "" {
			continue
		}
		if !merge && hunksTouch(d, lo-3, hi+3) {
			return c
		}
		lo, hi = shifted(d, lo), shifted(d, hi)
	}
	return ""
}

// shifted is where a line of the old side of a diff with no context is on
// its new side: moved by what the hunks before it added or took away.
func shifted(diff string, line int) int {
	delta := 0
	for _, m := range reHunkBoth.FindAllStringSubmatch(diff, -1) {
		start, _ := strconv.Atoi(m[1])
		n := 1
		if m[2] != "" {
			n, _ = strconv.Atoi(m[2])
		}
		n2 := 1
		if m[4] != "" {
			n2, _ = strconv.Atoi(m[4])
		}
		// A hunk that adds only (n == 0) comes after its start line.
		end := start + n - 1
		if n == 0 {
			end = start
		}
		if end < line {
			delta += n2 - n
		}
	}
	return line + delta
}

var reHunkBoth = regexp.MustCompile(`(?m)^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// containsKey says whether text holds an answer's key: a number as a
// whole number, anything else in any case.
func containsKey(text, key string) bool {
	if reNumber.MatchString(key) && reNumber.FindString(key) == key {
		return regexp.MustCompile(`(?:^|[^\w.,])` + regexp.QuoteMeta(key) + `(?:$|[^\w.,]|[.,](?:\D|$))`).MatchString(text)
	}
	return strings.Contains(strings.ToLower(text), strings.ToLower(key))
}

var reHunk = regexp.MustCompile(`(?m)^@@ -(\d+)(?:,(\d+))? \+`)

// hunksTouch says whether a unified diff with no context changes a line of
// the old side between lo and hi.
func hunksTouch(diff string, lo, hi int) bool {
	for _, m := range reHunk.FindAllStringSubmatch(diff, -1) {
		start, _ := strconv.Atoi(m[1])
		n := 1
		if m[2] != "" {
			n, _ = strconv.Atoi(m[2])
		}
		end := start + max(n, 1) - 1
		if start <= hi && end >= lo {
			return true
		}
	}
	return false
}

// Finding is one finding a review reports.
type Finding struct {
	Fault
	Text string  `json:"text"`
	Locs []Fault `json:"-"` // every place it cites, for a run's claims
}

// allRefs are every FILE:LINE[-END] and "FILE ... line N" a block cites.
func allRefs(block string) []Fault {
	var out []Fault
	for _, re := range []*regexp.Regexp{reFileLine, reLineWord} {
		for _, m := range re.FindAllStringSubmatch(block, -1) {
			line, _ := strconv.Atoi(m[2])
			end := 0
			if m[3] != "" {
				end, _ = strconv.Atoi(m[3])
			}
			out = append(out, Fault{File: m[1], Line: line, End: end})
		}
	}
	return out
}

var (
	reFileLine = regexp.MustCompile("([A-Za-z0-9_][A-Za-z0-9_./-]*\\.[A-Za-z0-9]+):(\\d+)(?:-(\\d+))?")
	reItemHead = regexp.MustCompile(`^#+\s*\**[MSN]\d+\b`)
	reBlock    = regexp.MustCompile(`^(#{1,6}\s|\s{0,3}(\d+\.|[-*])\s)`)
	reSevWord  = regexp.MustCompile(`(?i)\b(must[- ]fix|should[- ]fix|nit|note|minor|major|blocker|critical)\b|^\s*(?:#+\s*|\d+\.\s*|[-*]\s*)?\**([MSN])\d+\b`)
)

func severityOf(s string) string {
	m := reSevWord.FindStringSubmatch(s)
	if m == nil {
		return ""
	}
	w := strings.ToLower(strings.ReplaceAll(m[1], " ", "-"))
	switch {
	case w == "must-fix" || w == "blocker" || w == "critical" || m[2] == "M":
		return "must-fix"
	case w == "should-fix" || w == "major" || m[2] == "S":
		return "should-fix"
	case w != "" || m[2] == "N":
		return "nit"
	}
	return ""
}

// parseFindings reads a review's report: a finding is a heading or a list
// item that cites a file and a line in its block (FILE:LINE, or FILE ...
// line N), its severity its own word (must-fix, should-fix; M1, S2) or
// else its section's (a heading, or a line that is only the word: MUST).
func parseFindings(report string) []Finding {
	var out []Finding
	section := ""
	var cur []string
	level := 0
	flush := func() {
		if len(cur) == 0 {
			return
		}
		block := strings.Join(cur, "\n")
		cur = nil
		head := cur0(block)
		sev := severityOf(head)
		if sev == "" {
			sev = section
		}
		file, line, end := fileRef(block)
		if file == "" || sev == "" {
			return
		}
		out = append(out, Finding{Fault: Fault{File: file, Line: line, End: end, Severity: sev, Title: clip(strings.TrimLeft(head, "#-* 0123456789."), 160)}, Text: block})
	}
	for _, l := range strings.Split(report, "\n") {
		t := strings.TrimSpace(l)
		heading, bare := strings.HasPrefix(t, "#"), reSevHeader.MatchString(t)
		if heading || bare || reBlock.MatchString(l) {
			flush()
		}
		if heading || bare {
			n := 99 // a bare word is a section until the next heading
			if heading {
				n = len(t) - len(strings.TrimLeft(t, "#"))
			}
			s := severityOf(t)
			if h := strings.TrimSpace(strings.TrimLeft(t, "#")); bare || (s == "" && reSevHeader.MatchString(h)) {
				s = bareSeverity(h)
			}
			if s != "" && !reFileLine.MatchString(t) && !reItemHead.MatchString(t) {
				section, level = s, n
			} else if level != 0 && n <= level {
				section, level = "", 0
			}
		}
		cur = append(cur, l)
	}
	flush()
	return out
}

var (
	reSevHeader = regexp.MustCompile(`(?i)^\**(must[- ]?fix(es)?|musts?|should[- ]?fix(es)?|shoulds?|nits?|notes?)\**:?\s*(\(\d+\))?:?$`)
	reLineWord  = regexp.MustCompile("`?([A-Za-z0-9_][A-Za-z0-9_./-]*\\.[A-Za-z0-9]{1,5})`?[^\n]{0,80}?\\blines?\\s*~?(\\d+)(?:\\s*(?:-|to)\\s*(\\d+))?")
)

func bareSeverity(t string) string {
	w := strings.ToLower(strings.Trim(t, "*: ()0123456789"))
	switch {
	case strings.HasPrefix(w, "must"):
		return "must-fix"
	case strings.HasPrefix(w, "should"):
		return "should-fix"
	}
	return "nit"
}

// fileRef is the first file and line a block cites.
func fileRef(block string) (string, int, int) {
	m := reFileLine.FindStringSubmatchIndex(block)
	w := reLineWord.FindStringSubmatchIndex(block)
	pick := func(ix []int) (string, int, int) {
		line, _ := strconv.Atoi(block[ix[4]:ix[5]])
		end := 0
		if ix[6] >= 0 {
			end, _ = strconv.Atoi(block[ix[6]:ix[7]])
		}
		return block[ix[2]:ix[3]], line, end
	}
	switch {
	case m != nil && (w == nil || m[0] <= w[0]):
		return pick(m)
	case w != nil:
		return pick(w)
	}
	return "", 0, 0
}

func cur0(block string) string {
	first, _, _ := strings.Cut(block, "\n")
	return strings.TrimSpace(first)
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n]
	}
	return s
}

func mustTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(fmt.Sprintf("time %q: %v", s, err))
	}
	return t
}
