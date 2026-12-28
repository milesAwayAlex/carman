package supervisor

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"carman/internal/dispatch/lifecycle/records"
)

// ArchiveDir is where, under the session's directory, the files an archive
// kept a repository as (its bundle, patch and tar) are moved once the
// repository is put back from them.
const ArchiveDir = ".archive"

// UnfinishedFile is at the root of a session's volume restored from an
// archive until putBack has gone through all the archive kept
// (deploy/agent/session-tier writes it at the restore, and does not reduce
// a volume that has it to another archive): a pod cut off before that
// leaves the rest to the next, whatever tier the volume is on by then.
const UnfinishedFile = ".archive.unfinished"

// notBack is why kept.tsv names a directory of files that an earlier archive
// kept a repository as and the wake from it did not put back
// (session-tier's NOT_BACK): kept again, and not put back by itself.
const notBack = "whole (files of an earlier archive, not put back by the wake from it)"

// madeHere marks, in its git directory, a repository made beside its place
// to be moved in: one of that name without it is the session's own.
const madeHere = "archive-putback"

// resumedWords is what the first turn of a session resumed for a
// follow-up is told (ADR 0101): that its task stays finished, who
// asked and what the follow-up may spend, and where its storage came back
// from; for one restored from its archive, what was put back and what the
// archive had dropped, once the repositories it kept are put back; then
// where the task's transcripts and hand-overs are on its volume.
func (s *Supervisor) resumedWords(ctx context.Context, r *records.Resumed) string {
	var b strings.Builder
	t := s.reply.Task
	was := r.Was
	if r.First != "" {
		was += ": " + r.First
	}
	fmt.Fprintf(&b, "This session is resumed for a follow-up, asked by %s at %s. Its task %s finished (%s) and stays finished: "+
		"answer what is asked (a question, a report, an estimate) and end your turn; the session then suspends as before. "+
		"Do not finish, reopen or hand over the task. If what is asked is new work, do not start it here: say so in your answer, "+
		"and that it is a new task that follows this one (dispatcher task create 'TITLE' --agent %s --follows %s --done '...' --brief '...', by whoever may make one).",
		r.By, r.At.UTC().Format(time.RFC3339), t.ID, was, t.Agent, t.ID)
	if r.Budget > 0 {
		fmt.Fprintf(&b, " The follow-up may spend %d weighted tokens; past them the dispatcher stops it.", r.Budget)
	}
	b.WriteString("\n")
	switch r.From {
	case records.TierArchive:
		at := ""
		if r.Archive != nil {
			at = " made " + r.Archive.At.UTC().Format("2006-01-02")
		}
		fmt.Fprintf(&b, "Its storage was restored from its archive%s, which kept the conversation and only the work that was on no remote.\n", at)
		b.WriteString(putBack(ctx, s.Dir, s.logf))
	case records.TierForgotten:
		at := ""
		if r.Archive != nil && !r.Archive.Forgotten.IsZero() {
			at = " on " + r.Archive.Forgotten.UTC().Format("2006-01-02")
		}
		fmt.Fprintf(&b, "Nothing of it was kept: its archive was forgotten from the store%s, at the age the installation keeps archives (sessions.archiveDays). "+
			"Its conversation and working directory are gone; this is a new conversation under the same session, with only the task's record (dispatcher task show %s).\n", at, t.ID)
	case records.TierCold:
		b.WriteString("Its volume was restored whole from its cold copy (but for the installed dependencies it left out, if it says so): /session/work is as it was left.\n")
	default:
		b.WriteString("Its volume was kept: /session/work is as it was left.\n")
	}
	if r.From != records.TierArchive && there(filepath.Join(s.Dir, UnfinishedFile)) {
		b.WriteString("It came from the session's archive before that, and that wake was cut off before all the archive kept was put back; the rest is now.\n")
		b.WriteString(putBack(ctx, s.Dir, s.logf))
	}
	b.WriteString(historyWords(s.Dir, t, s.Session))
	return b.String()
}

// putBack puts back the repositories an archive kept under dir (kept.tsv):
// each kept as a bundle of its refs and HEAD, a patch of its changes and a
// tar of its untracked files is cloned again where it was, the patch
// applied and the files untarred, its remotes set again; the archive's
// files of it go to dir/.archive. It says, in words for the session, what
// was put back and what the archive dropped: the files repositories
// ignored (ignored.tsv) and the repositories that had nothing unpushed
// (pushed.tsv), to be cloned again. Done again, a repository put back is
// left as it is.
func putBack(ctx context.Context, dir string, logf func(string, ...any)) string {
	unfinished := filepath.Join(dir, UnfinishedFile)
	if err := os.WriteFile(unfinished, nil, 0o640); err != nil {
		logf("the volume is not marked as being put back: %v", err)
	}
	var back, failed, whole, codex, earlier, left []string
	for _, line := range readTSV(filepath.Join(dir, "kept.tsv")) {
		if len(line) < 2 {
			continue
		}
		rel, why := filepath.Clean(line[0]), line[1]
		if why == notBack {
			left = append(left, filepath.Join("/session", rel))
			continue
		}
		if rel == "." {
			// The volume's own directory was a repository: whole, its files
			// are all in place; by an archive from before that was so, not.
			if strings.HasPrefix(why, "whole") {
				whole = append(whole, "/session itself")
			} else {
				failed = append(failed, "/session itself (its bundle, patch and untracked files are in /session)")
			}
			continue
		}
		if !local(rel) {
			continue // "N files in no repository", kept as they were
		}
		if strings.HasPrefix(why, "whole") {
			whole = append(whole, rel)
			continue
		}
		if strings.HasPrefix(why, "Codex's conversations") {
			// A Codex home (ADR 0148, slice B3b): its files are back as
			// they were; no repository.
			codex = append(codex, rel)
			continue
		}
		err := putBackRepo(ctx, dir, rel)
		has := func(suffix string) bool {
			return slices.ContainsFunc(keptAs, func(f string) bool { return regular(filepath.Join(dir, ArchiveDir, rel, f+suffix)) })
		}
		if has(".1") {
			earlier = append(earlier, rel)
		}
		if err != nil {
			logf("repository %s was not put back: %v", rel, err)
			at := ""
			if has("") {
				at = fmt.Sprintf("; its bundle, patch and untracked files are in /session/%s/%s", ArchiveDir, rel)
			} else if slices.ContainsFunc(keptAs, func(f string) bool { return regular(filepath.Join(dir, rel, f)) }) {
				at = "; its bundle, patch and untracked files are in its place, /session/" + rel
			}
			failed = append(failed, fmt.Sprintf("%s (%v%s)", rel, err, at))
			continue
		}
		back = append(back, fmt.Sprintf("%s (%s)", rel, why))
	}
	// Ended by its pod's end, it is not done: the next pod goes on with it.
	if ctx.Err() == nil {
		if err := removed(unfinished); err != nil {
			logf("the volume stays marked as being put back: %v", err)
		}
	}
	var b strings.Builder
	if len(back) > 0 {
		fmt.Fprintf(&b, "Put back, with changes applied and untracked files restored: %s. "+
			"The archive's own files of them are in /session/%s.\n", strings.Join(back, ", "), ArchiveDir)
	}
	if len(whole) > 0 {
		fmt.Fprintf(&b, "Kept whole (see kept.tsv for why): %s.\n", strings.Join(whole, ", "))
	}
	if len(codex) > 0 {
		fmt.Fprintf(&b, "Of Codex's home, its conversations and the sessions' marks were kept, as they were: %s; its configuration and sign-in are laid out again at each start.\n", strings.Join(codex, ", "))
	}
	if len(failed) > 0 {
		fmt.Fprintf(&b, "Not put back: %s.\n", strings.Join(failed, "; "))
	}
	if len(left) > 0 {
		fmt.Fprintf(&b, "Not put back by an earlier wake, and kept since as an archive had them (a bundle, a patch, untracked files; perhaps the only copy of their work): %s.\n", strings.Join(left, ", "))
	}
	if len(earlier) > 0 {
		fmt.Fprintf(&b, "Files that earlier archives of this session kept are still in /session/%s, as NAME.1 and so on, not used now: of %s.\n", ArchiveDir, strings.Join(earlier, ", "))
	}
	b.WriteString("Dropped by the archive, and not here:")
	dropped := false
	if pushed := readTSV(filepath.Join(dir, "pushed.tsv")); len(pushed) > 0 {
		var ps []string
		for _, p := range pushed {
			for len(p) < 4 {
				p = append(p, "")
			}
			ps = append(ps, fmt.Sprintf("%s (from %s, at %s %s)", p[0], or(scrubURL(p[1]), "no remote named"), or(p[2], "a detached HEAD"), p[3]))
		}
		fmt.Fprintf(&b, " the repositories that had nothing unpushed, to be cloned again if you need them: %s;", strings.Join(ps, ", "))
		dropped = true
	}
	if ignored := readTSV(filepath.Join(dir, "ignored.tsv")); len(ignored) > 0 {
		var n int64
		for _, l := range ignored {
			if len(l) > 1 {
				x, _ := strconv.ParseInt(l[1], 10, 64)
				n += x
			}
		}
		fmt.Fprintf(&b, " %d paths the repositories ignore (%d bytes: build output, caches, local settings and credentials such as .env; listed in /session/ignored.tsv), to be made again;", len(ignored), n)
		dropped = true
	}
	if !dropped {
		b.WriteString(" nothing else it names;")
	}
	b.WriteString(" and everything outside /session (the home and /tmp are never kept).\n")
	return b.String()
}

// keptAs is the files an archive keeps a repository as, in the order they
// are moved aside: head, which every such repository has, last, so that
// while it is still in the repository's place the others may be too.
var keptAs = []string{"repo.bundle", "changes.patch", "untracked.tar", "remotes", "promisors", "local-refs", "head"}

// moveAside moves the archive's files of a repository from its place to
// kept, where a try cut off finds them. Those an earlier archive of the
// session left there (it was woken from one before, and what is in
// ArchiveDir is archived with the rest) are not this one's and may be all
// that is left of work not put back then: they are named NAME.1, NAME.2 and
// so on, neither read nor replaced. Only files are moved: a directory of
// such a name is another repository's place.
func moveAside(target, kept string) error {
	if err := os.MkdirAll(kept, 0o750); err != nil {
		return err
	}
	n := 1
	for slices.ContainsFunc(keptAs, func(f string) bool { return there(filepath.Join(kept, fmt.Sprintf("%s.%d", f, n))) }) {
		n++
	}
	earlier := func(f string) error {
		if p := filepath.Join(kept, f); regular(p) {
			return os.Rename(p, fmt.Sprintf("%s.%d", p, n))
		}
		return nil
	}
	// With a head in both places nothing of this archive has moved yet.
	if regular(filepath.Join(target, "head")) && regular(filepath.Join(kept, "head")) {
		for _, f := range keptAs {
			if err := earlier(f); err != nil {
				return err
			}
		}
	}
	for _, f := range keptAs {
		if !regular(filepath.Join(target, f)) {
			continue
		}
		if err := earlier(f); err != nil {
			return err
		}
		if err := os.Rename(filepath.Join(target, f), filepath.Join(kept, f)); err != nil {
			return err
		}
	}
	if !slices.ContainsFunc(keptAs, func(f string) bool { return regular(filepath.Join(kept, f)) }) {
		return errors.New("the archive's files of it are not there")
	}
	return nil
}

// clash says what under dst stands in the way of src put in with merge: a
// file src has too, but not the same, or a directory where src has a file
// or the other way round.
func clash(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		from, to := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		at, err := os.Lstat(to)
		if errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if e.IsDir() && at.IsDir() {
			if err := clash(from, to); err != nil {
				return err
			}
			continue
		}
		same := false
		switch {
		case e.Type() != at.Mode().Type():
		case e.Type().IsRegular():
			if same, err = sameFile(from, to); err != nil {
				return err
			}
		case e.Type() == os.ModeSymlink:
			a, errA := os.Readlink(from)
			b, errB := os.Readlink(to)
			same = errA == nil && errB == nil && a == b
		}
		if !same {
			return fmt.Errorf("%s is there already, and is not the same", to)
		}
	}
	return nil
}

func sameFile(a, b string) (bool, error) {
	x, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer x.Close()
	y, err := os.Open(b)
	if err != nil {
		return false, err
	}
	defer y.Close()
	p, q := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		n, errX := io.ReadFull(x, p)
		m, errY := io.ReadFull(y, q)
		if !bytes.Equal(p[:n], q[:m]) {
			return false, nil
		}
		for _, err := range []error{errX, errY} {
			if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
				return false, err
			}
		}
		if errX != nil || errY != nil {
			return true, nil // both at their end, having read as much
		}
	}
}

// merge moves what is in src into dst, into the directories dst has too,
// deleting nothing there; src's own .git last. Call clash first.
func merge(src, dst string) error {
	for _, d := range []string{src, dst} {
		shut, err := opened(d)
		if err != nil {
			return err
		}
		defer shut()
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	slices.SortStableFunc(entries, func(a, b os.DirEntry) int {
		return cmp.Compare(boolInt(a.Name() == ".git"), boolInt(b.Name() == ".git"))
	})
	for _, e := range entries {
		from, to := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if e.IsDir() && there(to) {
			err = merge(from, to)
		} else {
			err = move(from, to)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// opened lets the directory at path be written in if it has no write
// permission (a module cache's have none, and an archive keeps the modes of
// what it keeps whole), until what it returns gives it its mode back. A pod
// cut off before that leaves it so that it can be written in.
func opened(path string) (shut func(), err error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return func() {}, nil // whoever needs it there finds that out
	} else if err != nil {
		return nil, err
	}
	if !fi.IsDir() || fi.Mode()&0o300 == 0o300 {
		return func() {}, nil
	}
	if err := os.Chmod(path, fi.Mode()|0o300); err != nil {
		return nil, err
	}
	return func() { _ = os.Chmod(path, fi.Mode()) }, nil
}

// move is os.Rename, of a directory with no write permission too: moved to
// another, it is itself written in (its "..").
func move(from, to string) error {
	fi, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode()&0o200 != 0 {
		return os.Rename(from, to)
	}
	if err := os.Chmod(from, fi.Mode()|0o200); err != nil {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		_ = os.Chmod(from, fi.Mode())
		return err
	}
	return os.Chmod(to, fi.Mode())
}

// removeAll is os.RemoveAll, of a tree with directories that have no write
// permission too. It changes the modes of that tree's directories alone,
// and follows no link. A repository's mark (madeHere) goes last: cut off
// before, the next try finds the tree by it.
func removeAll(path string) error {
	if fi, err := os.Lstat(path); err != nil || !fi.IsDir() {
		return os.RemoveAll(path) // a link's .git is that of what it names
	}
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	for dir, last := range map[string]string{path: ".git", filepath.Join(path, ".git"): madeHere} {
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.Name() == last {
				continue
			}
			if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	return os.RemoveAll(path)
}

// putBackRepo puts back one repository kept as a bundle under dir/rel. It
// deletes nothing it finds there: other repositories the archive kept are
// in the same directories (a clone in a path this one ignores), put back
// before it or after.
func putBackRepo(ctx context.Context, dir, rel string) error {
	target := filepath.Join(dir, rel)
	kept := filepath.Join(dir, ArchiveDir, rel)
	// Made beside its place, from where a remote that is a relative path
	// is the same, and moved in from there. What a try cut off left by that
	// name is made anew; one without the mark is a repository an archive
	// kept, which may have the session's work.
	tmp := filepath.Join(filepath.Dir(target), ".git.putback."+filepath.Base(target))
	for there(tmp) && !there(filepath.Join(tmp, ".git", madeHere)) {
		tmp += ".1"
	}
	// All it writes in: down to its place, and to where the archive's files
	// of it go.
	for _, down := range []string{rel, filepath.Join(ArchiveDir, rel)} {
		p := dir
		for _, name := range strings.Split(down, string(filepath.Separator)) {
			p = filepath.Join(p, name)
			if fi, err := os.Lstat(p); err == nil && !fi.IsDir() {
				break // a link: what it names is not the archive's
			}
			shut, err := opened(p)
			if err != nil {
				return err
			}
			defer shut()
		}
	}
	if err := removeAll(tmp); err != nil {
		return err
	}
	defer removeAll(tmp)
	// There while the repository's own files move in, which may have the
	// names of the archive's (a head it tracks).
	moving := filepath.Join(target, ".git.putback")
	done := func() error {
		return errors.Join(removed(filepath.Join(target, ".git", madeHere)), removed(moving))
	}
	if there(filepath.Join(target, ".git")) { // put back already
		return done()
	}
	if !there(moving) {
		if err := moveAside(target, kept); err != nil {
			return err
		}
	}
	// A stash's log needs a name for its entry where the pod's git has none.
	env := os.Environ()
	for k, v := range map[string]string{"GIT_COMMITTER_NAME": "session", "GIT_COMMITTER_EMAIL": "session@localhost.invalid"} {
		if os.Getenv(k) == "" {
			env = append(env, k+"="+v)
		}
	}
	run := func(in io.Reader, args ...string) error {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", tmp}, args...)...)
		cmd.Env, cmd.Stdin = env, in
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	git := func(args ...string) error { return run(nil, args...) }
	if err := os.MkdirAll(filepath.Join(tmp, ".git"), 0o750); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmp, ".git", madeHere), nil, 0o640); err != nil {
		return err
	}
	if out, err := exec.CommandContext(ctx, "git", "init", "-q", tmp).CombinedOutput(); err != nil {
		return fmt.Errorf("git init: %v: %s", err, strings.TrimSpace(string(out)))
	}
	for _, r := range readTSV(filepath.Join(kept, "remotes")) {
		if len(r) >= 2 {
			if err := git("remote", "add", "--", r[0], scrubURL(r[1])); err != nil {
				return err
			}
		}
	}
	bundle := filepath.Join(kept, "repo.bundle")
	promisors := readTSV(filepath.Join(kept, "promisors"))
	partial := len(promisors) != 0
	if partial {
		// Only the session's pod can reach the promisor. Fetch its
		// history with the original filter before importing local objects.
		// Never select a remote helper from the archive's URL.
		env = append(env, "GIT_TERMINAL_PROMPT=0")
		if _, set := os.LookupEnv("GIT_ALLOW_PROTOCOL"); !set {
			env = append(env, "GIT_ALLOW_PROTOCOL=file:http:https:ssh:git")
		}
		for _, p := range promisors {
			if len(p) != 2 || p[0] == "" {
				return errors.New("invalid promisor in archive")
			}
			name, filter := p[0], p[1]
			if err := git("remote", "get-url", "--", name); err != nil {
				return err
			}
			if err := git("config", "remote."+name+".promisor", "true"); err != nil {
				return err
			}
			args := []string{"fetch", "-q", "--no-tags"}
			if filter != "" {
				if err := git("config", "remote."+name+".partialclonefilter", filter); err != nil {
					return err
				}
				args = append(args, "--filter="+filter)
			}
			if err := git(append(args, "--", name)...); err != nil {
				return fmt.Errorf("cannot fetch the partial clone's history from %s: %w", name, err)
			}
		}
		// A detached commit may have no ref but HEAD in the bundle.
		// An edit on a pushed branch needs no bundle at all. Restore
		// the local refs at their saved commits in either case.
		if regular(bundle) {
			if err := git("bundle", "unbundle", bundle); err != nil {
				return fmt.Errorf("cannot import the bundle using the prerequisites fetched from the promisor: %w", err)
			}
		}
		refs, err := os.Open(filepath.Join(kept, "local-refs"))
		if err != nil {
			return err
		}
		defer refs.Close()
		if err := run(refs, "update-ref", "--stdin"); err != nil {
			return fmt.Errorf("cannot restore the partial clone's refs (the promisor may no longer serve the saved history): %w", err)
		}
	} else if regular(bundle) {
		if err := git("fetch", "-q", "--update-head-ok", bundle, "+refs/*:refs/*"); err != nil {
			return err
		}
	}
	if partial || regular(bundle) {
		head := strings.TrimSpace(readFile(filepath.Join(kept, "head")))
		switch {
		case strings.HasPrefix(head, "ref: refs/"):
			if err := git("symbolic-ref", "HEAD", strings.TrimPrefix(head, "ref: ")); err != nil {
				return err
			}
		default:
			if head == "" {
				// An archive made before it kept HEAD's name: the commit.
				out, err := exec.CommandContext(ctx, "git", "bundle", "list-heads", bundle, "HEAD").Output()
				if f := strings.Fields(string(out)); err == nil && len(f) > 0 {
					head = f[0]
				}
			}
			if head == "" {
				return errors.New("the bundle names no HEAD")
			}
			if err := git("update-ref", "--no-deref", "HEAD", head); err != nil {
				return err
			}
		}
		if err := git("reset", "-q", "--hard"); err != nil {
			return err
		}
		// A stash is a ref with a log; the bundle kept its latest entry.
		if out, err := exec.CommandContext(ctx, "git", "-C", tmp, "rev-parse", "-q", "--verify", "refs/stash").Output(); err == nil {
			stash := strings.TrimSpace(string(out))
			if err := git("update-ref", "-d", "refs/stash"); err != nil {
				return err
			}
			if err := git("stash", "store", "-m", "kept by the archive", stash); err != nil {
				return err
			}
		}
	}
	if patch := filepath.Join(kept, "changes.patch"); regular(patch) {
		args := []string{"apply", "--binary", "--whitespace=nowarn"}
		if !partial && !regular(bundle) {
			args = append(args, "--index") // a repository with no commits: its staged changes
		}
		if err := git(append(args, patch)...); err != nil {
			return err
		}
	}
	if tar := filepath.Join(kept, "untracked.tar"); regular(tar) {
		if out, err := exec.CommandContext(ctx, "tar", "-C", tmp, "-xf", tar).CombinedOutput(); err != nil {
			return fmt.Errorf("tar: %v: %s", err, strings.TrimSpace(string(out)))
		}
	}
	// Into the place that held the archive's files, now moved aside, beside
	// what else it holds: other repositories, and what a try cut off had
	// moved there already, which is the same; its .git last, which says it
	// is put back.
	if err := os.MkdirAll(target, 0o750); err != nil {
		return err
	}
	if err := clash(tmp, target); err != nil {
		return err
	}
	if err := os.WriteFile(moving, nil, 0o640); err != nil {
		return err
	}
	if err := merge(tmp, target); err != nil {
		return err
	}
	return done()
}

func removed(path string) error {
	if !there(path) {
		return nil // nor what it would be in
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// scrubURL is a remote's address without what could be a credential (a
// URL's user, password, query and fragment), as the archive's reduce keeps
// it; for an archive made before the reduce scrubbed them.
func scrubURL(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		if i := strings.Index(s, "://"); i > 0 {
			return s[:i+3] + "(an address that could not be read)"
		}
		return s
	}
	if u.Scheme == "" {
		return s // a path, or host:path
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	return u.String()
}

// local says a path from an archive's list names a place under the
// session's directory.
func local(rel string) bool {
	return rel != "." && !filepath.IsAbs(rel) && rel != ".." && !strings.HasPrefix(rel, "../") && !strings.ContainsAny(rel, "\n\t") &&
		!strings.Contains(rel, " files in no repository")
}

func readTSV(path string) [][]string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out [][]string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if line := strings.TrimRight(sc.Text(), "\r"); line != "" {
			out = append(out, strings.Split(line, "\t"))
		}
	}
	return out
}

func readFile(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// regular says there is a file at path, not a directory or a link.
func regular(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().IsRegular()
}

// there says there is anything at path, were it a link to nothing.
func there(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
