package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func permitOf(t *testing.T, rules string) *Permit {
	t.Helper()
	p, err := ReadPermit([]byte(rules))
	if err != nil {
		t.Fatalf("the rules %s: %v", rules, err)
	}
	return p
}

func bash(line string) json.RawMessage {
	raw, _ := json.Marshal(map[string]string{"command": line})
	return raw
}

// M8: decision 9, condition 3 (ADR 0148, slice B5): a rule on a command is
// held on every simple command of a line as the shell reads it. The table
// of lines that must be refused under Bash(git push *): plain, compound,
// substituted, redirected, quoted, run by a wrapper, with a word the shell
// works out, and what cannot be parsed at all.
func TestM8ALineThatRunsADeniedCommandIsRefusedHoweverItIsWritten(t *testing.T) {
	p := permitOf(t, `{"deny":["Bash(git push *)","Bash(curl:*)","Bash(rm -rf /)"]}`)
	refused := map[string][]string{
		"plain": {
			`git push`, `git push origin main`, `/usr/bin/git push -f`, `git   push`, `curl http://x`, `curl`, `rm -rf /`,
		},
		"compound": {
			`cd repo && git push`, `true; git push`, `false || git push`, `echo hi | git push`, `git status & git push`,
			"echo a\ngit push", `(git push)`, `{ git push; }`, `if true; then git push; fi`, `if git push; then :; fi`,
			`for r in a b; do git push $r; done`, `while :; do git push; done`, `until git push; do sleep 1; done`,
			`case x in x) git push;; esac`, "case $x in\n a|b) echo no;;\n *) git push origin;;\nesac", `f() { git push; }; f`,
			`function f { git push; }`, `! git push`, `time git push`, `time -p git push`, `echo a |& git push`,
			`[[ -f a ]] && git push`, `((i++)); git push`, `x=(a b); git push`, `echo a # c` + "\n" + `git push`,
		},
		"substituted": {
			`echo $(git push)`, "echo `git push`", `echo "$(git push)"`, "echo \"a `git push` b\"", `x=$(git push)`,
			`echo ${x:-$(git push)}`, `echo "${x:-$(git push)}"`, `cat <(git push)`, `tee >(git push)`, `echo > "$(git push)"`,
			"cat <<EOF\n$(git push)\nEOF", "cat <<-EOF\n\t`git push`\n\tEOF", `echo $(echo $(git push))`, `x=(a $(git push))`,
			`echo "$(echo "$(git push)")"`, `for f in $(git push); do :; done`, `case $(git push) in x) :;; esac`,
		},
		"redirected": {
			`git push > /dev/null 2>&1`, `2>&1 git push`, `> out git push origin`, `git push < /dev/null`, `git push &> log`,
			`git push 2>>log`, `git push <<< input`, "git push <<EOF\nx\nEOF",
		},
		"quoted": {
			`"git" push`, `g\it push`, `'git' 'push' x`, `git "push"`, `git pu''sh`, "git \\\npush",
		},
		"wrapped": {
			`env GIT_TRACE=1 git push`, `env -i git push`, `timeout 10 git push`, `timeout -s KILL 10 git push`, `nohup git push &`,
			`sh -c 'git push'`, `bash -lc "cd x && git push"`, `/bin/bash -c 'git push' arg0`, `eval "git push"`, `eval git push`,
			`command git push`, `exec git push`, `xargs git push`, `xargs -n 1 git push`, `sudo -u x git push`, `trap 'git push' EXIT`,
			`nice -n 5 git push`, `FOO=1 git push`, `FOO=$(id) BAR=2 git push`, `sh -c "sh -c 'git push'"`, `env sh -c 'git push'`,
			`bash -c 'echo $(git push)'`, `setsid nohup git push`, `busybox sh -c 'git push'`,
			`bash -euo pipefail -c 'git push origin main'`, `bash -eo pipefail -c 'git push'`, `bash -o pipefail -c 'git push'`,
			`bash -c -- 'git push'`, `bash -c "cd $dir && git push"`, `trap "git push $remote" EXIT`,
			`sudo -E env "PATH=$PATH" git push`, `env FOO="$BAR" git push`, `timeout "$T" git push`,
			`time -- git push`, `eval -- 'git push origin main'`, `find . -name x -exec git push {} \;`, `find . -execdir git push \;`,
		},
		"a wrapper's flags, long, in a cluster, or not known": {
			`timeout --signal KILL 5 git push origin main`, `timeout --kill-after 5 60 git push origin main`,
			`timeout --signal=KILL 5 git push`, `timeout -vk 1 5 git push`, `env --chdir /tmp git push origin main`,
			`env --unset GIT_DIR git push origin main`, `env -a foo git push`, `env --argv0 foo git push`,
			`nice --adjustment 5 git push`, `stdbuf --output L git push`, `stdbuf -oL git push`, `ionice --class 3 git push`,
			`ionice -tc 3 git push`, `xargs --max-args 1 git push`, `xargs --max-procs 2 git push`, `xargs --delimiter , git push`,
			`xargs -0n 1 git push`, `xargs -l git push`, `xargs -i git push`, `exec -la foo git push`,
			`timeout --not-a-flag x 5 git push`, `nice -z 3 git push`, `sudo --not-known x git push`,
			`flock /tmp/lock git push`, `flock -n /tmp/lock git push`, `watch -n 5 git push`, `taskset 0x3 git push`,
			`chrt -f 10 git push`, `timeout --signal KILL 5 bash -c 'git push'`, `timeout --foo x 5 env -u A sh -c 'git push'`,
		},
		"a carriage return, which is a character to bash": {
			"cat > f.txt <<EOF\r\nhello\r\nEOF\r\ngit push origin main\r\necho done\r\n", "true \r# x; git push origin main",
		},
		"what bash reads otherwise than it looks": {
			"echo $[ 1 << 2 ]\ngit push origin main", `arr=(a b)#c; git push origin main`, `x=(a)~ git push`, `>&-git push`,
			"cat <<EOF\\\nEOF\n$(git push)\nEOFEOF\n",
		},
		"a shell that reads the line's here document": {
			"bash -s -- a b <<'EOF'\ngit push origin \"$1\"\nEOF", "bash -s a <<EOF\ngit push\nEOF", "bash - <<EOF\ngit push\nEOF",
			"bash /dev/stdin <<EOF\ngit push\nEOF", "{ bash; } <<EOF\ngit push\nEOF", "(bash) <<EOF\ngit push\nEOF",
			"bash -c 'bash' <<EOF\ngit push\nEOF", "source /dev/stdin <<EOF\ngit push\nEOF", ". /dev/stdin <<< 'git push'",
			"cat <<'EOF' | bash\ngit push\nEOF", "env X=1 bash <<EOF\ngit push\nEOF",
		},
		"a shell's script on the line": {
			"bash <<'EOF'\nset -e\ncd repo\ngit push origin main\nEOF", "sh <<EOF\ngit push\nEOF", "bash -s <<-EOF\n\tgit push\n\tEOF",
			`bash <<< 'git push'`, `sh <<< "cd x && git push"`, "env X=1 bash -e <<'EOF'\ngit push\nEOF", "bash <<'A' && echo done\ngit push\nA",
			"bash <<'EOF'\nsh <<'IN'\ngit push\nIN\nEOF", `bash <<< "$script"`, "bash <<EOF\n$cmd push\nEOF", "bash <<'EOF'\necho 'unclosed\nEOF",
		},
		"a # inside a [[ ]] test's pattern, which is the word's own": {
			"while read -r line; do\n  [[ $line =~ ^[[:space:]]*(#|$) ]] && continue\n  git push origin \"$line\"\n  [[ -n $line ]] && echo pushed\ndone <<< \"main\"",
			"[[ $x =~ ^(a|#) ]]; git push; [[ a ]]", "[[ $x == @(a|#*) ]]\ngit push\n[[ a ]]", "[[ $x =~ (a|b)# ]] && git push origin main; [[ -n x ]]",
			"[[ a == a ||#x ]] #\n b == b ]] && git push origin main", "[[ $x =~ (a ]] b) ]] && git push", "[[ a == a && #c\n b == b ]] && git push",
		},
		"a word the shell works out among a shell's or a wrapper's flags": {
			`bash ${DEBUG:+-x} -c 'git push origin main'`, `sh $SHFLAGS -c "git push origin main"`, `bash -$F -c 'git push'`,
			`bash "$C" 'git push origin main'`, "bash $O <<EOF\ngit push origin main\nEOF", `timeout $TIMEOUT_OPTS 60 git push origin main`,
			`timeout ${KILL:+-k 5} 60 git push origin main`, `timeout -s KILL $O 5 git push origin main`, `bash $O -c "$cmd"`, `timeout $O 5 $cmd`,
			`nice -n $N git push`, `env FOO=$BAR git push`, `timeout "$T" 60 git push`, `nice -"$F" 5 git push`, `bash -o $O -c 'git push'`,
		},
		"where a wrapper's command begins": {
			`xargs --max-a 1 --max-p 2 git push origin main`, `timeout --sig KILL --preserve-status 5 sh -c "git push origin main"`,
			`sudo FOO=bar git push origin main`, `sudo -u root FOO=bar git push origin main`, `env -- A=1 git push origin main`, `env a.b=1 git push`,
			`flock /tmp/lock -c 'git push origin main'`, `flock -c 'git push' /tmp/lock`, `flock /tmp/lock $cmd`, `chrt -o 0 $cmd`,
			`taskset -c 0 bash -c "$cmd"`, `find . -exec $cmd \;`, `find . -exec sh -c 'git push origin '"$b" \;`, `watch 'git push origin main'`,
			`sudo -s 'git push origin main'`, `xargs --max-a 1 echo "$x"`, `timeout --frob 5 "$cmd"`,
			`timeout "$O" 5 $cmd`, `timeout "$O" -v 5 sh -c "$cmd"`, `timeout "$O" --kill-after=1 $T git status`, `flock "$L" "$G" push`,
			"bash -- $O <<EOF\ngit push origin main\nEOF", "sh -- ${Z:+-x} /dev/fd/3 3<<EOF\ngit push origin main\nEOF", "bash - ${Z:+-x} <<< 'git push'",
		},
		"what xargs reads, put into the command": {
			`echo 'git push origin main' | xargs -I{} sh -c '{}'`, `echo push | xargs -I{} git {} origin main`, `echo push | xargs git`,
			`xargs -0I{} git {} origin main`, `xargs -i git {}`, `xargs --replace=X git X`, `xargs -I {} sh -c 'git {} origin'`, `echo push | xargs -IX --max-a 1 git X origin main`, `xargs --max-a 1 -IX git X`, `ls | xargs bash`,
		},
		"what bash reads otherwise than it looks, again": {
			"echo \"$\\\n(git push origin main)\"", "cat <<EOF\n$\\\n(git push origin main)\nEOF", `echo $(( echo \( ) ; git push origin main; echo \))`,
			"cat <<EOF\nx\nEO\\\nF\ngit push origin main", "echo \"${x:-$'\\''}\"\ngit push origin main\necho \"${y:-'}\"",
			`bash -rcfile /dev/null -c 'git push'`, `bash -init-file F -c 'git push'`, `bash -oc pipefail 'git push'`, `bash -eOc extglob 'git push'`,
			`>&-FOO=1 git push origin main`, "exec 3<<EOF\ngit push origin main\nEOF\nbash /dev/fd/3", "cat <<EOF\nx\\\nEOF\nit's\nEOF\ngit push\necho '",
		},
		// The third review's: lines the fixes to the second had opened,
		// and those it found beside them.
		"=~ where it is no operator of a [[ ]] test": {
			"[[ $x == =~ ]] ; git push origin main; [[ -n $x ]]", "[[ -n =~ ]] && git push origin main; [[ -n $x ]]",
			"[[ =~ ]]\ngit push origin main\n[[ -n $x ]]", "[[ ! -n =~ ]] && git push; [[ a ]]", "[[ a == b || =~ ]] && git push; [[ a ]]",
		},
		"a shell's flags as bash and as another shell reads them": {
			"bash -e -posix pipefail <<EOF\ngit push origin main\nEOF", "bash -e -verbose pipefail <<EOF\ngit push origin main\nEOF",
			`bash -e -posix pipefail <<< 'git push origin main'`, "sh -e -posix pipefail <<EOF\ngit push origin main\nEOF",
			`bash -e -rcfile "git push origin $b"`, "bash +s x <<EOF\ngit push origin main\nEOF", `bash +c "git push origin $b"`,
			"dash -posix pipefail <<EOF\ngit push origin main\nEOF", "/bin/sh -c -s /dev/stdin <<EOF\ngit push origin main\nEOF",
			`rbash -c 'git push origin main'`, "bash /dev/./stdin <<EOF\ngit push origin main\nEOF", `/bin/sh -c "[[ a; git push origin main; echo ]]"`,
			`sh -c '(( 1 )); echo ) ; git push origin main; ( echo (( 1 ))'`, `bash "$F" 'git push origin main'`, `bash "$F" x "$cmd"`,
			"bash \"$F\" <<EOF\ngit push origin main\nEOF", `bash "$script" "$arg"`, `bash $script`,
			`bash "$E" -c '$0 push origin main' git`, `sh -e "-$F" -c 'let "x[\$(git push origin main)]=1"'`, `bash "$E" -O extglob -c '$0 push origin main' git`,
			`bash "$X" -- '-x; git push origin main'`,
		},
		"a wrapper's flag with what the shell works out glued on, which may come out empty": {
			`timeout "-s$E" KILL 5 git push origin main`, `nice "-n$E" 5 git push origin main`, `env "-u$E" X git push origin main`,
			`stdbuf "-o$E" L git push origin main`, `exec -a"$V" echo git push origin main`, `echo push | xargs -I"$R" git X origin main`,
			`timeout -k"$E" 1 5 git push`, `timeout "$A" "$B" git push`, `timeout "$A" 5 "$B" git push`, `flock "$L" -w 5 git push`,
		},
		"-- after a wrapper's own word, and an own word that is none": {
			`chrt -b 0 -- git push origin main`, `chrt -o git push origin main`, `timeout 5 -- git push`, `timeout git push`, `taskset -c 0 -- git push`,
			`timeout ' 5' git push`, `timeout +5 git push`, `timeout 1e1 git push`, `timeout 0x5 git push`, `timeout INF git push`, `timeout x 5 git push`,
			`chrt -f ' 1' git push`, `timeout "$T" KILL 5 git push`, `timeout "$T" kill "$d" "$cmd"`,
		},
		"the string flock gives a shell, glued to its flag": {
			`flock -c'git push origin main' /tmp/lock`, `flock --command='git push' /tmp/lock`, `flock -c"$cmd" /tmp/lock`, `flock --command="$cmd" /tmp/lock`,
			`flock "-c$E" 'git push origin main' /tmp/lock`, `flock "$L" 'git push origin main' /tmp/lock`, `flock -nc'git push' /tmp/lock`, `flock --comm='git push' /tmp/lock`,
		},
		"a here document pending where a substitution runs over a newline": {
			"cat <<EOF; echo $(echo a\ngit push origin main\nEOF\n)\nEOF", "cat <<EOF $(echo a\ngit push origin main\nEOF\n)\nEOF",
			"cat <<EOF; x=${y:-$(echo a\ngit push origin main\nEOF\n)}\nEOF",
		},
		"env -S however it is spelt, find's {}, a reference to an array, strings a builtin evaluates": {
			`env -vS 'nice git push origin main'`, `env --split 'nice git push origin main'`, `env -u X -vS 'nice git push origin main'`,
			`env -iS 'git push'`, `env --s='git push'`, `find push -exec git {} origin main \;`, `find . -name push -execdir git {} \;`,
			`ref='a[@]'; a=(); timeout -s "${!ref}" 5 5 git push origin main`, `let 'x[$(git push origin main)]=1'`,
			`mapfile -t -C 'git push origin main;:' -c 1 a <<< x`, `readarray -C 'git push' -c 1 a < f`,
		},
		// The fourth review's: what the fixes to the third had opened.
		"=~ after a first word bash takes for one, however it is made": {
			"[[ -q =~ (a ]] # ) ]] ; git push origin main", "[[ a \\\n =~ (a ]] # ) ]] ; git push origin main", "[[ <(echo a) =~ (a ]] # ) ]] ; git push origin main",
			"[[ $(echo a)b =~ (a ]] # ) ]] ; git push origin main", "[[ a$((1))b =~ (a ]] # ) ]] ; git push origin main", "[[ a =~\\\n (a ]] # ) ]] ; git push origin main",
			"[[ a =~ \\\n (a ]] # ) ]] ; git push origin main", "[[ $x == @(a ]] # ) ]] ; git push origin main", "[[ $x != +(a|b ]] # ) ]] ; git push origin main",
			"[[ -i =~ (a ]] # ) ]]\ngit push origin main", "[[ 'a' =~ (a ]] # ) ]] ; git push", "[[ a\\ b =~ (a ]] # ) ]] ; git push", "[[ ! a =~ (a ]] # ) ]] ; git push",
			"[[ ( a =~ (a ]] # ) ) ]] ; git push", "[[ a == b && c =~ (a ]] # ) ]] ; git push", "[[ a ]\\\n] ; git push; [[ a ]]",
			// The fifth review's: the bracket of a group of the test's ends the word after =~.
			"[[ ( foo =~ a)]] ; git push origin main ]]", "[[ ( $x =~ a)]]\ngit push origin main\n]]", "[[ ( -n =~ a)]] || git push origin main ]]",
			"[[ ( foo =~ a) ]] ; git push origin main ]]", "[[ ( foo =~ (a)b)]] ; git push origin main ]]", "[[ ( ( foo =~ a))]] ; git push origin main ]]",
			"[[ foo =~ a;]] ; git push origin main ]]", "[[ ( foo =~ a&&b )]] ; git push origin main ]]", "[[ foo =~ a<b ]] ; git push origin main ]]",
			"[[ ( foo =~ )]] ; git push origin main ]]",
		},
		"a wrapper's own word the program reads otherwise than it looks, or that comes out as --": {
			"timeout \v5 \"$G\" push origin main", "chrt -o \v0 \"$G\" push origin main", "timeout -k \v5 5 \"$G\" push origin main", "timeout \v5 git push",
			`flock "$A" -n git push origin main`, `flock -e "$B" -n git push origin main`, `flock "$A" --verbose git push`, `flock "$A" -c "$G" push`,
			`timeout "$A" -v git push`,
		},
		"a script a shell that is not bash reads to its fault, a descriptor under another name": {
			"sh -c '[[ a\ngit push origin main\n( ]]'", "sh <<'EOF'\n[[ a\ngit push origin main\n( ]]\nEOF", "bash /proc/thread-self/fd/0 <<EOF\ngit push origin main\nEOF",
			"bash /dev/std$N <<EOF\ngit push origin main\nEOF", `/bin/sh -c "eval '[[ a; git push origin main; echo ]]'"`, `flock /tmp/l -c '[[ a; git push origin main; echo ]]'`,
		},
		"a word the shell works out": {
			`git $sub origin`, `git "$@"`, `git push$x`, `git pu* origin`, `git {push,pull}`, `git push "$remote"`,
		},
		"unparsable, or a name not known": {
			`echo 'unclosed`, `echo "unclosed`, `echo $(`, "echo `x", `$cmd push`, `"$GIT" push`, `gi? push`, `{git,push}`,
			`coproc git push`, `echo a ) b`, `eval "$x"`, `bash -c "$script"`, `env -S 'git push'`, `((x=$(git push)))`,
			`echo $((1+$(git push)))`, `echo ${x`, `echo a;;`, `$(echo git) push`, `timeout $t git push`, `{fd}>out git push`,
			`echo (a)`, `trap "$x" EXIT`, `~user/bin/git push`,
		},
	}
	for kind, lines := range refused {
		for _, line := range lines {
			if why := p.Decide("Bash", bash(line), "/work", "/home/agent"); why == "" {
				t.Errorf("%s: the line %q is not refused", kind, line)
			}
		}
	}
	// And what the rules are not about is let through, so that the hold is
	// on the commands and not on every line.
	for _, line := range []string{
		`git status`, `git pull --rebase`, `echo git push`, `echo 'git push'`, `echo "git push"`, `git log --grep push`,
		`gitpush`, `git pushx`, `ls; echo done > out`, "cat <<'EOF'\n$(git push)\nEOF", `git commit -m "push it"`,
		`if [[ -f a && $x =~ ^(a|b)$ ]]; then echo ok; fi`, `for ((i=0;i<3;i++)); do echo $i; done`, `x=(a b c); echo "${x[@]}"`,
		`echo $((1+2))`, `# git push`, `echo a # git push`, `rm -rf ./build`, `go test ./... 2>&1 | tail -5`, `echo "$HOME" '$(git push)'`,
		`ls | xargs -I{} echo {}`, `xargs -n1 -P4 -I{} sh -c 'echo {}'`, `env FOO="$BAR" make test`, `sudo -E env "PATH=$PATH" make install`,
		`timeout "$T" go test ./...`, `bash -c "cd $dir && make"`, `trap "rm -f $tmp" EXIT`, `sudo apt-get install -y curl`, `command -v curl`,
		`timeout 60 grep -rn "git push" docs/`, `echo {a}`, "python3 - <<'PY'\nprint('git push')\nPY", `bash -euo pipefail -c 'git status'`,
		`timeout --signal KILL 5 git status`, `nohup pip install curl`, `find . -name '*.go' -exec grep -l push {} \;`, "printf 'a\r\n'",
		`sh script.sh`, "bash script.sh <<'EOF'\ngit push\nEOF", "cat <<'EOF'\ngit push\nEOF", "bash <<'EOF'\ngit status\nEOF", `bash <<< 'git status'`, `env FOO=1 make build`, `timeout 60 go build ./...`, `[ -f a ] && echo yes`, `test -d x || mkdir -p x`,
		`grep -rn "git push" docs/`, `printf '%s\n' a b`, `echo {}`, `find . -name '*.go' -exec gofmt -l {} +`, `command -v git`,
		"cat > f <<'EOF'\nline with `ticks` and $(parens)\nEOF", "while read -r l; do echo \"$l\"; done < file",
		// Everyday lines the second review's fixes must leave alone.
		"while read -r line; do\n  [[ $line =~ ^[[:space:]]*(#|$) ]] && continue\n  echo \"$line\"\ndone < file", `[[ -n $x ]] && echo "# no comment"`,
		`[[ $a == b* || ( -f c && ! -d d ) ]] && echo yes`, `xargs -P "$(nproc)" -n 1 echo`, `bash --version`, "cat > notes.md <<'EOF'\n# It's a note\nEOF\nbash --version",
		`flock "$lock" make build`, `timeout "$T" make -j4 build`, `bash ./run-$n.sh`, `bash "$HOME/x.sh" arg`, `find . -name '*.txt' -exec cat {} +`, `ls | xargs -I{} cp {} /tmp/`,
		`nice -5 make`, `env -u FOO make`, `timeout 5 make "$target"`, `timeout -k 5 60 go test "$pkg"`, `sudo -E make install`, `xargs -0 -r rm -f`,
		`echo $(( "$a" + 1 ))`, `echo "${x:-'quoted'}"`, `nice -n "$N" make`, `env FOO="$BAR" BAZ=1 make "$t"`, `stdbuf -oL make "$t"`,
		`bash -c 'echo "$1"' _ "$arg"`, `sh -c "make $target"`, `command -v git`, `nohup make "$t" &`,
		// Everyday lines the third review found refused, which pass again.
		`timeout "$TIMEOUT" ./run.sh "$target"`, `timeout "${TIMEOUT:-60}" wget -q "$url"`, `flock -w 10 "$lockfile" -c "echo $msg >> log"`,
		`bash "$script"`, `bash "$DIR"/run.sh`, `bash "$DIR/run.sh" "$arg"`, `timeout 1.5m make`, `timeout -k 5 10 make "$t"`, `chrt -b 0 make`,
		`taskset -c 0,2-3 make`, `taskset 0x3 make`, `timeout 5 -- make`, `[[ $x =~ ^a ]] && echo yes`, `[[ ! $x =~ ^(a|b) && -n $y ]] && echo yes`,
		`sh -c '[ -f a ] && echo yes'`, `timeout "$T" cp "$src" "$dst"`, `timeout "$T" ssh -o BatchMode=yes "$host" "$remote"`, `chrt "$PRIO" make "$a" "$b"`,
		`taskset "$MASK" make "$a" "$b"`, "bash <<'EOF'\nfor ((i=0;i<3;i++)); do [[ $i =~ ^(1|2)$ ]] && echo $i; done\nEOF",
		"if [[ -n \"$a\" && \\\n      -n \"$b\" ]]; then echo both; fi", `[[ $f == *.@(jpg|png) ]] && echo image`, `[[ -q == "$x" ]] && echo quiet`, `[[ "$a" < "$b" ]] && echo less`,
		`[[ -f a && ( -d b || -e c ) ]] && echo yes`, `[[ ! ( -f a ) ]] && echo no`, `[[ $x == +([0-9]) ]] && echo digits`, `[[ -z ${x:-} || $x != "y" ]] && echo`,
		`[[ $(id -u) -eq 0 ]] && echo root`, `[[ ( $x =~ ^a ) && -n $y ]] && echo yes`, `[[ ( $x =~ ^(a|b)$) ]] && echo yes`, `[[ $x =~ a|b ]] && echo yes`, `[[ "$x" =~ ^[0-9]+$ ]] || exit 1`, `[[ $# -gt 0 && $1 == -* ]] && echo flag`, `sh -c 'if [ "$1" = x ]; then echo y; fi' _ x`,
		`flock "$lock" -c "make $t"`, `bash "$DIR"/run.sh`, `flock -c'make build' /tmp/lock`, `flock /tmp/lock -c "make $t"`, `flock "$lock" make build`, `find . -name '*.orig' -exec rm {} \;`, `env -u FOO -i make`, `let x=1+2`, `mapfile -t lines < file`,
	} {
		if why := p.Decide("Bash", bash(line), "/work", "/home/agent"); why != "" {
			t.Errorf("the line %q is refused: %s", line, why)
		}
	}
	// A command given as its words (the shell tool's other form).
	argv, _ := json.Marshal(map[string][]string{"command": {"bash", "-lc", "cd x && git push"}})
	if why := p.Decide("Bash", argv, "/work", "/home/agent"); why == "" {
		t.Error("a command given as words that run a denied line is not refused")
	}
	if why := p.Decide("Bash", json.RawMessage(`{"cmd":"x"}`), "/work", "/home/agent"); why == "" {
		t.Error("a shell call whose command cannot be told is not refused")
	}
	// Bash denied whole: every line.
	if why := permitOf(t, `{"deniedTools":["Bash"]}`).Decide("Bash", bash("true"), "/", "/"); why == "" {
		t.Error("with Bash denied a line is run")
	}
}

// M8: the parser gives every simple command of a line, wherever it stands,
// with its redirections; a word's quoting is taken off, and a word the
// shell works out is marked.
func TestM8TheShellParserGivesEverySimpleCommand(t *testing.T) {
	show := func(cmds []ShellCommand) string {
		var out []string
		for _, c := range cmds {
			var w []string
			for _, x := range c.Words {
				if x.Dynamic {
					w = append(w, x.Text+"~")
				} else {
					w = append(w, x.Text)
				}
			}
			for _, r := range c.Redirs {
				w = append(w, map[bool]string{true: ">", false: "<"}[r.Write]+r.Target.Text)
			}
			out = append(out, strings.Join(w, " "))
		}
		return strings.Join(out, " | ")
	}
	for line, want := range map[string]string{
		`a b && c "d e" || f`:                 `a b | c d e | f`,
		`A=1 B="$(x y)" c > out 2>&1 < in`:    `x y | c >out <in`,
		`echo "a $b c" '$d' e\ f $g ~/h *.go`: `echo a ~ $d e f ~ ~/h ~`,
		"a <<E\n$(b)\nE\nc":                   `b | a | c`,
		`(a; b) | { c; }`:                     `a | b | c`,
		`a 2>/dev/null >>log &>all >|force`:   `a >/dev/null >log >all >force`,
		`for x in 1 2; do a "$x"; done; b`:    `a ~ | b`,
		`a "x"'y'z "" ''`:                     `a xyz  `,
		`[ -f x ] && [[ a < b ]] ; c`:         `[ -f x ] | c`,
		`a $'x\ny' "b"`:                       `a ~ b`,
		`a <&3 >&- >&file 3<>rw`:              `a >file >rw`,
		`pre${x}post a`:                       `pre~ a`,
	} {
		cmds, err := ParseShell(line)
		if err != nil || show(cmds) != want {
			t.Errorf("%q: %q %v, want %q", line, show(cmds), err, want)
		}
	}
	if _, err := ParseShell(strings.Repeat("$(", shellMaxDepth+5) + "x" + strings.Repeat(")", shellMaxDepth+5)); err == nil {
		t.Error("a line nested past the bound is parsed")
	}
	if _, err := ParseShell(strings.Repeat("a ", shellMaxLine)); err == nil {
		t.Error("a line past the bound is parsed")
	}
}

// M8: a deny on file access where the shell is free is held on the patch
// tool's paths, on the known programs' arguments, on redirections and on
// the image viewer, links and .. resolved; and the session's record is
// told that it is held no further.
func TestM8ADenyOnFilesIsHeldOnThePatchToolAndTheKnownPrograms(t *testing.T) {
	root := t.TempDir()
	root, _ = filepath.EvalSymlinks(root)
	home, work := filepath.Join(root, "home"), filepath.Join(root, "work")
	for _, d := range []string{home + "/.ssh", work + "/docs", work + "/sub", root + "/secrets"} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(root+"/secrets", work+"/link"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root+"/secrets", root+"/through"); err != nil {
		t.Fatal(err)
	}
	p := permitOf(t, `{"deny":["Read(~/.ssh/**)","Edit(~/.ssh/**)","Read(/`+root+`/secrets/**)","Edit(/docs/**)","Write(/docs/**)","Read(.env)","Edit(//etc/**)","Read(/`+root+`/work/link/**)"]}`)
	patch := func(text string) json.RawMessage {
		raw, _ := json.Marshal(map[string]string{"command": text})
		return raw
	}
	for _, c := range []struct {
		tool   string
		input  json.RawMessage
		denied bool
	}{
		{"Bash", bash(`cat ~/.ssh/id_rsa`), true},
		{"Bash", bash(`head -n1 ` + root + `/secrets/key`), true},
		{"Bash", bash(`cat ../secrets/key`), true},
		{"Bash", bash(`cat link/key`), true},
		{"Bash", bash(`grep -r token ~/.ssh/*`), true},
		{"Bash", bash(`cat ~/.ssh/"$f"`), true},
		{"Bash", bash(`wc -l < ~/.ssh/id_rsa`), true},
		{"Bash", bash(`echo x > docs/a.md`), true},
		{"Bash", bash(`echo x | tee docs/b.md`), true},
		{"Bash", bash(`cd sub && cat .env`), true},
		{"Bash", bash(`cat sub/.env`), true},
		{"Bash", bash(`sh -c 'cat ~/.ssh/id_rsa'`), true},
		{"Bash", bash(`echo "$(cat ~/.ssh/id_rsa)"`), true},
		// A rule that names its files through a link.
		{"Bash", bash(`cat ` + root + `/through/key`), true},
		// After a cd the line names.
		{"Bash", bash(`cd /etc && echo x > hosts`), true},
		{"Bash", bash(`(cd /etc; rm hosts)`), true},
		{"Bash", bash(`cd ~/.ssh && echo x > config`), true},
		{"Bash", bash(`cd docs && touch new.md`), true},
		{"Bash", bash(`cd /tmp && echo x > hosts`), false},
		// The home and the working directory as variables.
		{"Bash", bash(`echo k >> "$HOME/.ssh/authorized_keys"`), true},
		{"Bash", bash(`cat $HOME/.ssh/id_rsa`), true},
		{"Bash", bash(`cat "${HOME}/.ssh/id_rsa"`), true},
		{"Bash", bash(`cat "$PWD/.env"`), true},
		{"Bash", bash(`cat "$HOME/notes.txt"`), false},
		// The directory a rule names the files of, whole.
		{"Bash", bash(`cp -r ~/.ssh /tmp/x`), true},
		{"Bash", bash(`ls ` + root + `/secrets`), true},
		{"Bash", bash(`tar czf x.tgz ` + root + `/secrets/`), true},
		{"Bash", bash(`mv x /etc/`), true},
		{"Bash", bash(`ls /`), false},
		{"Bash", bash(`grep -rn todo .`), false},
		// The fifth cd of a line, and the directory a wrapper names.
		{"Bash", bash(`cd /tmp && ls; cd /var && ls; cd /usr && ls; cd /opt && ls; cd /etc && echo x > hosts`), true},
		{"Bash", bash(`env -C /etc touch hosts`), true},
		{"Bash", bash(`env --chdir=/etc touch hosts`), true},
		{"Bash", bash(`env -C /tmp touch hosts`), false},
		// The home as a variable, quoted by itself or not, with a pattern after.
		{"Bash", bash(`cat "$HOME"/.ssh/id_rsa`), true},
		{"Bash", bash(`cat "${HOME}"/.ssh/id_rsa`), true},
		{"Bash", bash(`echo k >> "$HOME"/.ssh/authorized_keys`), true},
		{"Bash", bash(`cat "$PWD"/.env`), true},
		{"Bash", bash(`cat $HOME/.ssh/id_*`), true},
		{"Bash", bash(`cat "$HOME"/'.ssh'/id_rsa`), true},
		{"Bash", bash(`cat "$HOME"/notes.txt`), false},
		{"Bash", bash(`cat $HOMEDIR/.ssh/id_rsa`), false},
		// A path after a = (dd's, a flag's).
		{"Bash", bash(`dd if=/dev/zero of=/etc/hosts`), true},
		{"Bash", bash(`tee --output-error=warn docs/x.md`), true},
		// The same where the path begins with the home as a variable.
		{"Bash", bash(`dd if=/tmp/k of=$HOME/.ssh/authorized_keys`), true},
		{"Bash", bash(`dd if=$HOME/.ssh/id_rsa of=/tmp/k`), true},
		{"Bash", bash(`dd if=/tmp/k of="$HOME"/.ssh/authorized_keys`), true},
		{"Bash", bash(`grep -f key --file=$HOME/.ssh/x .`), true},
		{"Bash", bash(`tar -cf /tmp/x.tar --directory=$HOME/.ssh .`), true},
		{"Bash", bash(`dd if=/tmp/k of=$HOME/notes.txt`), false},
		{"Bash", bash(`cat ~+/.env`), true},
		{"Bash", bash(`cat ~+/README.md`), false},
		{"Bash", bash(`dd if=/dev/zero of=~+/../home/.ssh/k`), true},
		{"Bash", bash(`dd if=/dev/zero of=~+/out.bin`), false},
		// Seven relative cd's on a line are within the bound.
		{"Bash", bash(`cd a && ls; cd b && ls; cd c && ls; cd d && ls; cd e && ls; cd f && ls; cd g && ls`), false},
		{"Bash", bash(`cd a && ls; cd b && ls; cd c && ls; cd d && ls; cd e && ls; cd f && ls; cd /etc && touch hosts`), true},
		// Codex's patch program named on a line of the shell.
		{"Bash", bash("apply_patch <<'EOF'\n*** Begin Patch\n*** Add File: " + home + "/.ssh/x\n+x\n*** End Patch\nEOF"), true},
		{"Bash", bash("echo; apply_patch '*** Begin Patch\n*** Update File: docs/a.md\n@@\n-a\n+b\n*** End Patch'"), true},
		{"Bash", bash(`apply_patch "$patch"`), true},
		{"Bash", bash(`applypatch`), true},
		{"Bash", bash("apply_patch <<'EOF'\n*** Begin Patch\n*** Add File: src/ok.txt\n+x\n*** End Patch\nEOF"), false},
		{"Bash", bash(`cat README.md`), false},
		{"Bash", bash(`echo x > out.txt`), false},
		{"Bash", bash(`$tool README.md`), false},
		{"Bash", bash(`echo 'unclosed`), true},
		{"apply_patch", patch("*** Begin Patch\n*** Update File: docs/a.md\n@@\n-a\n+b\n*** End Patch"), true},
		{"apply_patch", patch("*** Begin Patch\n*** Add File: src/a.go\n+x\n*** End Patch"), false},
		{"apply_patch", patch("*** Begin Patch\n*** Update File: src/a.go\n*** Move to: docs/a.go\n*** End Patch"), true},
		{"apply_patch", patch("*** Begin Patch\n*** Add File: ok.txt\n+x\n *** Add File: " + home + "/.ssh/x\n+x\n*** End Patch"), true},
		{"apply_patch", patch("*** Begin Patch\n*** Add File: ok.txt\n+x\n\u00a0*** Add File: " + home + "/.ssh/x\n+x\n*** End Patch"), true},
		{"apply_patch", patch("*** Begin Patch\n*** Add File: ok.txt\n+x\n\v*** Update File: docs/a.md\r\n+x\n*** End Patch"), true},
		{"apply_patch", patch("no file named"), true},
		{"view_image", json.RawMessage(`{"path":"` + home + `/.ssh/shot.png"}`), true},
		{"view_image", json.RawMessage(`{"path":"shot.png"}`), false},
	} {
		why := p.Decide(c.tool, c.input, work, home)
		if (why != "") != c.denied {
			t.Errorf("%s %s: denied %q, want denied %v", c.tool, c.input, why, c.denied)
		}
	}
	if len(p.Notes()) == 0 || !strings.Contains(strings.Join(p.Notes(), " "), "no further") {
		t.Errorf("the session's record is not told how far the rules on files are held: %q", p.Notes())
	}
}

// M8: decision 9, condition 2: a rule on a tool is held on Codex's name
// for it; a tool the seam's table does not name is refused in a pod under
// deny rules; and a pod under none is asked nothing.
func TestM8ARuleOnAToolIsHeldOnCodexsToolAndAnUnknownToolRefused(t *testing.T) {
	p := permitOf(t, `{"deniedTools":["Artifact","mcp__notes__delete","Agent"],"deny":["mcp__vault__*","mcp__whole","WebFetch(domain:example.com)"]}`)
	for tool, denied := range map[string]bool{
		"mcp__notes__delete": true, "mcp__notes__read": false, "mcp__vault__get": true, "mcp__vaultier__get": false,
		"mcp__whole__any": true, "mcp__wholesome__any": false,
		"spawn_agent": true, "multi_agent_v1spawn_agent": true, "multi_agent_v1__send_input": true,
		"update_plan": false, "goals__get_goal": false, "goalsget_goal": false, "view_image": false, "list_agent_models": false,
		"brand_new_tool": true, "write_stdin": true, "exec": true,
	} {
		if why := p.Decide(tool, json.RawMessage(`{}`), "/work", "/home/agent"); (why != "") != denied {
			t.Errorf("%s: denied %q, want denied %v", tool, why, denied)
		}
	}
	if why := p.Decide("read_mcp_resource", json.RawMessage(`{"server":"vault","uri":"x"}`), "/", "/"); why == "" {
		t.Error("a denied server's resource is read")
	}
	if why := p.Decide("read_mcp_resource", json.RawMessage(`{"server":"notes","uri":"x"}`), "/", "/"); why != "" {
		t.Errorf("a resource of a server not denied whole is refused: %s", why)
	}
	// Codex gives the hook an MCP tool's name with every character that is
	// not a letter, a digit or _ made _, a mark where two names collide or
	// one is cut short, and a mark before the server's where its servers
	// are told apart by environment (codex-mcp, 0.177.4): a rule holds the
	// name however it was made.
	named := permitOf(t, `{"deniedTools":["mcp__git-hub"],"deny":["mcp__my-server__*","mcp__gh__create-issue","mcp__gh___hidden"]}`)
	for tool, denied := range map[string]bool{
		"mcp__my_server__list": true, "mcp__gh__create_issue": true, "mcp__git_hub__x": true, "mcp__gh__hidden": true,
		"mcp__gh__create_issue_0123456789ab": true, "mcp__gh__create_0123456789ab": true, "mcp__gh_0123456789ab__create_issue": true,
		"mcp__0123456789ab__my_server__list": true, "mcp__my_server_0123456789ab__list": true,
		"mcp__gh__list": false, "mcp__github__x": false, "mcp__my_server2__list": false, "mcp__gh__create_issue_now": false,
		"mcp__gh__other_0123456789ab": false, "mcp__gh___0123456789ab": true, "mcp__gh_0123456789ab___0123456789ab": true,
	} {
		if why := named.Decide(tool, json.RawMessage(`{}`), "/work", "/home/agent"); (why != "") != denied {
			t.Errorf("%s: denied %q, want denied %v", tool, why, denied)
		}
	}
	for input, denied := range map[string]bool{`{"server":"my-server"}`: true, `{"server":" my-server "}`: true, `{"server":"my_server"}`: true,
		`{"server":"git-hub","uri":"x"}`: true, `{"server":"gh"}`: false, `{}`: true,
		// The key as Codex reads it, exactly: another's is no server named.
		`{"SERVER":"gh"}`: true, `{"ſerver":"gh"}`: true, `{"Server":"gh","uri":"x"}`: true} {
		if why := named.Decide("read_mcp_resource", json.RawMessage(input), "/", "/"); (why != "") != denied {
			t.Errorf("read_mcp_resource %s: denied %q, want denied %v", input, why, denied)
		}
	}
	if !p.Fetch() {
		t.Error("a deny on fetching does not ask for Codex's hosted search to be off")
	}
	// A shell call is not parsed where no rule is on commands or files.
	if why := p.Decide("Bash", bash(`echo 'unclosed`), "/", "/"); why != "" {
		t.Errorf("a line is refused though no rule is about commands: %s", why)
	}
	none := permitOf(t, `{}`)
	if !none.Empty() || none.Decide("brand_new_tool", nil, "/", "/") != "" || none.Decide("Bash", bash("git push"), "/", "/") != "" {
		t.Error("a pod under no rule is refused something")
	}
	// A rule in a shape the seam cannot translate is an error, never
	// dropped; and so are rules that do not read, or are not there.
	for _, bad := range []string{`{"deny":["Skill(deploy)"]}`, `{"deniedTools":["Publish"]}`, `{"deny":["mcp__a__b(x)"]}`,
		`{"deny":["Bash(x) y"]}`, `{"deny":["Read__*"]}`, `{"deny":"Bash"}`, `{"allow":[]}`, `not json`, ``} {
		if _, err := ReadPermit([]byte(bad)); err == nil {
			t.Errorf("the rules %s are read", bad)
		}
	}
	if _, err := LoadPermit(filepath.Join(t.TempDir(), "none.json")); err == nil {
		t.Error("rules that are not there are taken for none")
	}
}

// M8: the seam's table of Codex's tools: each row of a kind the hook
// holds, and one that does not run PreToolUse says why that is no way
// round it.
func TestM8TheTableOfCodexsToolsSaysHowEachIsHeld(t *testing.T) {
	kinds := map[string]bool{"shell": true, "patch": true, "read": true, "mcp-resource": true, "agent": true, "fetch": true, "plain": true, "refused": true, "none": true}
	seen := map[string]bool{}
	for _, tool := range CodexTools() {
		if !kinds[tool.Kind] || seen[tool.Name] || tool.Name == "" {
			t.Errorf("the row %+v: no kind the hook holds, or named twice", tool)
		}
		seen[tool.Name] = true
		if tool.Kind == "none" && tool.Why == "" {
			t.Errorf("%s does not run the hook and the table does not say why that is no way round it", tool.Name)
		}
		if tool.Kind == "refused" && !strings.Contains(tool.Why, "`dispatcher send owner '") {
			t.Errorf("%s is refused and the table does not say what to use instead", tool.Name)
		}
		if tool.Kind != "none" && codexToolKind(tool.Name) != tool.Kind {
			t.Errorf("%s: held as %q, the table says %s", tool.Name, codexToolKind(tool.Name), tool.Kind)
		}
	}
	for _, need := range []string{"exec_command", "apply_patch", "write_stdin", "exec", "web_search", "multi_agent_v1__spawn_agent", "collaboration__spawn_agent"} {
		if !seen[need] {
			t.Errorf("the table does not name %s", need)
		}
	}
	for tool, kind := range seam.Permit.Rules {
		switch kind {
		case "shell", "read", "write", "fetch", "agent", "absent":
		default:
			t.Errorf("the rule's tool %s has the kind %q, which ReadPermit does not know", tool, kind)
		}
	}
}

// M8: the tools of the second form of Codex's subagents (multi_agent v2),
// by the names its hook gives them, are held as the first form's: refused
// under a rule on Agent, let through under any other; web.run is held as
// fetching; the clock is let through; and the three that ask or tell a
// person past the dispatcher are refused under any rule, in words that
// say what to use instead.
func TestM8TheToolsOfTheReleasesNewerModelsAreHeld(t *testing.T) {
	agent, commands := permitOf(t, `{"deniedTools":["Agent"]}`), permitOf(t, `{"deny":["Bash(git push:*)"]}`)
	for _, tool := range []string{"spawn_agent", "send_message", "followup_task", "wait_agent", "interrupt_agent", "list_agents"} {
		for _, name := range []string{"collaboration" + tool, "collaboration__" + tool} {
			if why := agent.Decide(name, json.RawMessage(`{}`), "/", "/"); !strings.Contains(why, "Agent") {
				t.Errorf("%s under a rule on Agent: %q", name, why)
			}
			if why := commands.Decide(name, json.RawMessage(`{}`), "/", "/"); why != "" {
				t.Errorf("%s under a rule on a command alone: %q", name, why)
			}
		}
	}
	for _, rule := range []string{"WebFetch", "WebSearch"} {
		if why := permitOf(t, `{"deniedTools":["`+rule+`"]}`).Decide("webrun", json.RawMessage(`{}`), "/", "/"); why == "" {
			t.Errorf("web.run is let through under a rule on %s", rule)
		}
	}
	for _, tool := range []string{"webrun", "clockcurr_time", "clocksleep"} {
		if why := commands.Decide(tool, json.RawMessage(`{}`), "/", "/"); why != "" {
			t.Errorf("%s under a rule on a command alone: %q", tool, why)
		}
	}
	// The hook's name to the letter: a tool of another namespace, or of
	// none, that shares one's own name is one the table does not name.
	for _, tool := range []string{"run", "sleep", "curr_time", "send_message", "followup_task", "list_agents", "interrupt_agent", "wait_agent", "close_agent",
		"imagegen", "Run", "web_run", "WebRun", "clock_sleep", "agentsspawn_agent", ""} {
		if why := commands.Decide(tool, json.RawMessage(`{}`), "/", "/"); !strings.Contains(why, "not in the table") {
			t.Errorf("%q, which is no tool of the table's by the hook's name: %q", tool, why)
		}
	}
	for _, tool := range []string{"create_goal", "get_goal", "update_goal", "spawn_agent"} {
		if why := commands.Decide(tool, json.RawMessage(`{}`), "/", "/"); why != "" {
			t.Errorf("%s, which Codex names so in the hook, under a rule on a command alone: %q", tool, why)
		}
	}
	for _, tool := range []string{"request_user_input", "request_user_input_async", "send_message_to_user_async"} {
		if why := commands.Decide(tool, json.RawMessage(`{}`), "/", "/"); !strings.Contains(why, "`dispatcher send owner '") {
			t.Errorf("%s: %q; want it refused, and what to use instead", tool, why)
		}
	}
}

// M8: decision 9, condition 2: the tools a request offers are read
// wherever the release puts them: beside the input, in it
// (additional_tools), in a namespace, declared in code mode's exec, and,
// for those that declaration leaves out, in what a script said it may
// call. What offers a tool and does not read is an error or a name of its
// own, never passed over.
func TestM8TheToolsARequestOffersAreReadWhereverTheyAre(t *testing.T) {
	exec := `{"type":"custom","name":"exec","description":"Run.\ndeclare const tools: { exec_command(args: {}): Promise<{}>; };\ndeclare const tools: { web__run(args: {}): Promise<{}>; };"}`
	for _, c := range []struct{ what, request, want string }{
		{"beside the input", `{"tools":[` + exec + `,{"type":"web_search"},{"type":"function","name":"wait"}]}`, "exec exec_command web__run web_search wait"},
		{"in the input, in namespaces", `{"input":[{"type":"message","role":"user","content":"hi"},{"type":"additional_tools","role":"developer","tools":[{"type":"namespace","name":"functions","tools":[` + exec +
			`]},{"type":"namespace","name":"collaboration","tools":[{"type":"function","name":"spawn_agent"},{"type":"function","name":"wait_agent"}]}]}]}`,
			"exec exec_command web__run collaboration__spawn_agent collaboration__wait_agent"},
		{"a namespace with nothing that reads", `{"tools":[{"type":"namespace","name":"new"}]}`, "new"},
		{"what a script said", `{"tools":[{"type":"custom","name":"exec"}],"input":[{"type":"custom_tool_call","name":"exec","input":"code-mode-tools: no ;"},{"type":"custom_tool_call_output","call_id":"c","output":[{"type":"input_text","text":"Script completed\ncode-mode-tools: exec_command goals__get_goal ;\n"}]}]}`,
			"exec exec_command goals__get_goal"},
	} {
		got, err := CodexOffered([]byte(c.request))
		if err != nil || strings.Join(got, " ") != c.want {
			t.Errorf("%s: %q, %v; want %q", c.what, got, err, c.want)
		}
	}
	if got, err := CodexOffered([]byte(`{"input":[{"type":"additional_tools","tools":"other"}]}`)); err == nil {
		t.Errorf("additional_tools that do not read are passed over: %q", got)
	}
	if !strings.Contains(CodexAllToolsScript, CodexAllToolsMark) || strings.ContainsAny(CodexAllToolsScript, "\n") {
		t.Errorf("the script %q", CodexAllToolsScript)
	}
}

// The stand-in's record of the release's model list keeps each listed
// model's entry whole but for its texts, by name.
func TestM8TheRecordOfTheReleasesModels(t *testing.T) {
	got, err := CodexModelsRecord([]byte(`{"models":[{"slug":"b","visibility":"list","new_key":{"n":1.50},"base_instructions":"long","upgrade":{"to":"c"}},{"slug":"hidden","visibility":"hide"},{"slug":"a","visibility":"list","description":"d","multi_agent_version":"v2"}]}`))
	want := "[\n" + `{"multi_agent_version":"v2","slug":"a","visibility":"list"},` + "\n" + `{"new_key":{"n":1.50},"slug":"b","upgrade":null,"visibility":"list"}` + "\n]\n"
	if err != nil || string(got) != want {
		t.Errorf("the record:\n%s%v\nwant\n%s", got, err, want)
	}
	for _, bad := range []string{`{}`, `{"models":[{"slug":"x","visibility":"hide"}]}`, `no`} {
		if _, err := CodexModelsRecord([]byte(bad)); err == nil {
			t.Errorf("%s is a model list", bad)
		}
	}
}

// M8: a patch or the viewer given a path Codex reads otherwise than it is
// written (a tab, which Codex takes out of a relative path before it joins
// it; a blank after the patch line's colon, which it keeps) is refused
// under a rule on files, by the patch tool and on a line of the shell
// (ADR 0148, decision 9, slice B5; found in slice C4's review).
func TestM8APathCodexReadsOtherwiseIsRefusedUnderARuleOnFiles(t *testing.T) {
	p := permitOf(t, `{"deny":["Edit(/held/**)","Read(/held/**)"]}`)
	patch := func(f string) json.RawMessage {
		raw, _ := json.Marshal(map[string]string{"command": "*** Begin Patch\n*** Add File: " + f + "\n+x\n*** End Patch"})
		return raw
	}
	view, _ := json.Marshal(map[string]string{"path": "he\tld/x"})
	for _, f := range []string{"he\tld/x", ".\t./held/x", " /held/x", "/he\tld/x"} {
		if why := p.Decide("apply_patch", patch(f), "/", "/home/a"); why == "" {
			t.Errorf("a patch to %q was let through", f)
		}
	}
	if why := p.Decide("view_image", view, "/", "/home/a"); why == "" {
		t.Error("the viewer on he<TAB>ld/x from / was let through")
	}
	// On a line of the shell, the unclear patch beside a clear one (Codex's
	// apply_patch takes its argument, and not the here document).
	line := "apply_patch \"*** Begin Patch\n*** Add File: he\tld/x\n+x\n*** End Patch\" <<'EOF'\n*** Begin Patch\n*** Add File: /free/y\n+x\n*** End Patch\nEOF"
	shell, _ := json.Marshal(map[string]any{"command": []string{"bash", "-lc", line}})
	if why := p.Decide("Bash", shell, "/", "/home/a"); why == "" {
		t.Error("a line giving apply_patch an unclear patch beside a clear one was let through")
	}
	if why := p.Decide("apply_patch", patch("/free/x"), "/", "/home/a"); why != "" {
		t.Errorf("a patch beside the rule was refused: %s", why)
	}
}

// The tools of the table that Codex's requirements switch off, by the
// table's column off (decision 9, condition 2): the chart's for an entry
// under a deny rule take the shell that is typed into, and the hosted
// search where a rule denies fetching; the image's take none; a key under
// another table, commented out or of another value takes nothing.
func TestCodexSwitchedOff(t *testing.T) {
	image, err := os.ReadFile("../../deploy/agent/codex-requirements.toml")
	if err != nil {
		t.Fatal(err)
	}
	held := `# Laid by the chart
allow_managed_hooks_only = true
allowed_web_search_modes = [ "disabled" ] # a rule denies fetching

[features]
hooks = true
unified_exec = false

[rules]
prefix_rules = [
  { pattern = [{ token = "git" }, { token = "push" }], decision = "forbidden", justification = "the installation's rule # denies it" },
]
`
	for _, c := range []struct{ name, requirements, want string }{
		{"the image's", string(image), ""},
		{"held, a rule on fetching", held, "web__run web_search write_stdin"},
		{"held", strings.Replace(held, "allowed_web_search_modes", "# allowed_web_search_modes", 1), "write_stdin"},
		{"dotted", "features.unified_exec=false\n", "write_stdin"},
		{"another table", "[other]\nunified_exec = false\n", ""},
		{"an array of tables", "[features]\n[[other]]\nunified_exec = false\n", ""},
		{"another value", "[features]\nunified_exec = true\n", ""},
		{"the refusal", "allow_local = false\n", ""},
		{"a quoted #", "[features]\nx = \"a \\\" # b\" # c\nunified_exec = false # off\n", "write_stdin"},
	} {
		if got := strings.Join(CodexSwitchedOff([]byte(c.requirements)), " "); got != c.want {
			t.Errorf("%s: switched off %q, not %q", c.name, got, c.want)
		}
	}
	for _, tool := range CodexTools() {
		if tool.Off != "" {
			if _, _, ok := tomlKeyValue(tool.Off); !ok {
				t.Errorf("%s: its off (%q) is not KEY = VALUE", tool.Name, tool.Off)
			}
		}
	}
}

// codexToolsRecord is the record of the tools the pinned release offers
// (testdata), by the model each section is of, in their order. A line that
// is of no section, or a model named twice, fails.
func codexToolsRecord(t *testing.T, raw string) (models []string, tools map[string][]string, err error) {
	t.Helper()
	tools = map[string][]string{}
	for i, line := range strings.Split(raw, "\n") {
		name, isModel := strings.CutPrefix(line, "model ")
		switch {
		case line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "tag "):
		case isModel:
			if _, twice := tools[name]; twice {
				return nil, nil, fmt.Errorf("line %d names the model %s again", i+1, name)
			}
			models, tools[name] = append(models, name), []string{}
		case len(models) == 0:
			return nil, nil, fmt.Errorf("line %d, %q, is of no model", i+1, line)
		default:
			m := models[len(models)-1]
			tools[m] = append(tools[m], line)
		}
	}
	return models, tools, nil
}

// codexRecordFaults says what a record lacks: a model of each kind the
// release lists (its entry's tool_mode and multi_agent_version, which
// decide the tools it is given), each with the tools such a model has, and
// every tool the table says a requirement switches off.
func codexRecordFaults(t *testing.T, raw string) []string {
	t.Helper()
	models, tools, err := codexToolsRecord(t, raw)
	if err != nil {
		return []string{err.Error()}
	}
	list, err := os.ReadFile("../../cmd/dispatcher/codex-release-models.json")
	if err != nil {
		t.Fatal(err)
	}
	var listed []struct {
		Slug   string
		Mode   string `json:"tool_mode"`
		Agents string `json:"multi_agent_version"`
	}
	if err := json.Unmarshal(list, &listed); err != nil {
		t.Fatal(err)
	}
	var faults []string
	kinds, slugs, recorded := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, m := range listed {
		slugs[m.Slug] = true
		kind := fmt.Sprintf("tool_mode %q, multi_agent_version %q", m.Mode, m.Agents)
		offered, asked := tools[m.Slug]
		kinds[kind] = kinds[kind] || asked
		if !asked {
			continue
		}
		has := func(name string) bool { return slices.Contains(offered, name) }
		if !has("exec_command") || !has("apply_patch") || has("exec") != strings.HasPrefix(m.Mode, "code_mode") ||
			has("collaboration__spawn_agent") != (m.Agents == "v2") || has("exec") && has("multi_agent_v1__spawn_agent") != (m.Agents == "v1") {
			faults = append(faults, fmt.Sprintf("the tools of %s are not those of its kind (%s): %q", m.Slug, kind, offered))
		}
		for _, name := range offered {
			recorded[name] = true
		}
	}
	for kind, asked := range kinds {
		if !asked {
			faults = append(faults, "no model asked of the kind "+kind)
		}
	}
	for _, m := range models {
		if !slugs[m] {
			faults = append(faults, m+" is no model the release lists")
		}
	}
	for _, tool := range CodexTools() {
		if tool.Off != "" && !recorded[tool.Name] {
			faults = append(faults, fmt.Sprintf("no %s, which a requirement switches off (%s): write it anew where none is", tool.Name, tool.Off))
		}
	}
	return faults
}

// The record of the tools the pinned release offers (testdata), written
// where no requirement switches one off, has a section for each kind of
// model the release lists and every tool the table says a requirement
// switches off: a record written anew without either would lose it unseen,
// as the check of the release asks the models the record names, and holds
// each turn to its section less what is switched off.
func TestCodexRecordHoldsEachKindOfModelAndWhatIsSwitchedOff(t *testing.T) {
	b, err := os.ReadFile("testdata/codex-release-tools")
	if err != nil {
		t.Fatal(err)
	}
	raw := string(b)
	for _, fault := range codexRecordFaults(t, raw) {
		t.Errorf("the record: %s", fault)
	}
	v2 := strings.Index(raw, "model gpt-6.3-astra\n")
	if v2 < 0 {
		t.Fatal("no section of gpt-6.3-astra")
	}
	for what, broken := range map[string]string{
		"with no sections":         regexp.MustCompile(`(?m)^model .*\n`).ReplaceAllString(raw, ""),
		"without v2's":             raw[:v2],
		"with v2's empty":          raw[:v2] + "model gpt-6.3-astra\n",
		"with one of another list": raw + "model gpt-0\nexec_command\n",
		"with one twice":           raw + raw[v2:],
		"with no web_search":       strings.Replace(raw, "\nweb_search\n", "\n", 1),
	} {
		if len(codexRecordFaults(t, broken)) == 0 {
			t.Errorf("a record %s passes", what)
		}
	}
}
