package slots

import (
	"slices"
	"strconv"
	"strings"
)

// Names are the commands the agent image puts its wrapper in front of
// (deploy/agent/Dockerfile links each of them to build-slot). Match knows
// each of them; any other name is never heavy.
var Names = []string{"go", "npm", "npx", "pnpm", "pnpx", "yarn", "turbo", "tsc", "jest", "vitest"}

// Command is what the wrapper made of a command line.
type Command struct {
	// Heavy: it takes a slot.
	Heavy bool
	// What is what is recorded of it: the tool and what it was asked to
	// run ("pnpm run build", "go test ./..."), never its whole line.
	What string
	// turbo is where turbo's own arguments begin in the line, when the
	// command runs turbo's tasks; -1 otherwise.
	turbo int
}

func light() Command { return Command{turbo: -1} }

func heavy(what string) Command { return Command{Heavy: true, What: what, turbo: -1} }

// Match says whether a command line is a heavy command: a build, a type
// check, a lint, a test suite, a run of a monorepo's tasks. One that
// watches, prints its version or help, or installs is not.
func Match(name string, args []string) Command {
	switch name {
	case "go":
		return matchGo(args)
	case "tsc":
		return matchTsc(args)
	case "jest", "vitest":
		return matchTest(name, args)
	case "turbo":
		return matchTurbo(name, args, 0)
	case "npm":
		return matchNpm(args)
	case "npx", "pnpx":
		return matchExec(name, args, 0)
	case "pnpm", "yarn":
		return matchRunner(name, args, 0)
	}
	return light()
}

// info: it only says something of itself.
func info(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		switch a {
		case "--version", "-v", "--help", "-h":
			return true
		}
	}
	return false
}

// watching: it runs until stopped.
func watching(args []string, short bool) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		switch a {
		case "--watch", "--watchAll", "--watch=true", "--watchAll=true":
			return true
		case "-w":
			if short {
				return true
			}
		}
	}
	return false
}

// watchingAnywhere: a package runner's line asks its script to watch,
// before or after "--" (pnpm test --watch, npm test -- --watch).
func watchingAnywhere(args []string) bool {
	for _, a := range args {
		switch a {
		case "--watch", "--watchAll", "--watch=true", "--watchAll=true":
			return true
		}
	}
	return false
}

// next is the index of the first argument at or after i that is not a
// flag, skipping the values of the flags that take one (given as
// "--flag value"); len(args) if none.
func next(args []string, i int, valued map[string]bool) int {
	for ; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return len(args)
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			return i
		}
		if valued[a] && !strings.Contains(a, "=") {
			i++
		}
	}
	return len(args)
}

func set(words ...string) map[string]bool {
	m := map[string]bool{}
	for _, w := range words {
		m[w] = true
	}
	return m
}

var goValued = set("-C", "-o", "-run", "-skip", "-bench", "-count", "-timeout", "-tags", "-p", "-parallel", "-cpu",
	"-coverprofile", "-covermode", "-coverpkg", "-exec", "-ldflags", "-gcflags", "-asmflags", "-mod", "-modfile",
	"-pkgdir", "-toolexec", "-overlay", "-pgo", "-vet", "-shuffle", "-benchtime", "-blockprofile", "-cpuprofile",
	"-memprofile", "-mutexprofile", "-outputdir", "-trace", "-fuzz", "-fuzztime")

// matchGo: go test, build, vet and install, of any package or pattern
// (one package compiles its whole tree of dependencies, cold); not one
// that only prints what it would do (-n).
func matchGo(args []string) Command {
	i := next(args, 0, goValued)
	if i == len(args) {
		return light()
	}
	sub := args[i]
	if !slices.Contains([]string{"test", "build", "vet", "install"}, sub) {
		return light()
	}
	var pkgs []string
	for j := i + 1; j < len(args); j++ {
		a := args[j]
		if a == "--" || a == "-args" {
			break
		}
		switch a {
		case "-n", "-h", "-help", "--help":
			return light()
		}
		if strings.HasPrefix(a, "-") {
			if goValued[a] && !strings.Contains(a, "=") {
				j++
			}
			continue
		}
		pkgs = append(pkgs, a)
	}
	return heavy(clip(strings.TrimSpace("go " + sub + " " + strings.Join(pkgs, " "))))
}

var tscValued = set("-p", "--project", "--outDir", "--target", "--module", "--lib", "--jsx", "--rootDir")

// matchTsc: any type check or build of TypeScript's compiler that is not
// watching and not only saying something.
func matchTsc(args []string) Command {
	if info(args) || watching(args, true) {
		return light()
	}
	for _, a := range args {
		switch a {
		case "--init", "--showConfig", "--listFilesOnly", "--all":
			return light()
		}
	}
	what := "tsc"
	for i, a := range args {
		switch {
		case a == "-b" || a == "--build":
			what = "tsc --build"
		case (a == "-p" || a == "--project") && i+1 < len(args):
			return heavy("tsc -p " + clip(args[i+1]))
		}
	}
	return heavy(what)
}

func clip(s string) string {
	if len(s) > 60 {
		return s[:60] + "…"
	}
	return s
}

// matchTest: jest or vitest running tests once.
func matchTest(name string, args []string) Command {
	if info(args) || watching(args, false) {
		return light()
	}
	for _, a := range args {
		switch a {
		case "--listTests", "--showConfig", "--clearCache", "--init":
			return light()
		}
	}
	if name == "vitest" {
		if i := next(args, 0, set("--config", "-c", "--root", "-r", "--project", "--dir", "--mode", "--reporter")); i < len(args) {
			switch args[i] {
			case "watch", "dev", "init", "list":
				return light()
			case "run", "bench", "related":
				return heavy("vitest " + args[i])
			}
		}
	}
	return heavy(name)
}

// turboLight are turbo's commands that run no task.
var turboLight = set("daemon", "prune", "login", "logout", "link", "unlink", "gen", "generate", "info", "telemetry",
	"ls", "query", "bin", "completion", "scan", "watch", "devtools", "docs", "boundaries", "config", "help")

var turboValued = set("--filter", "-F", "--concurrency", "--cache-dir", "--graph", "--log-order", "--output-logs",
	"--log-prefix", "--env-mode", "--cwd", "--api", "--team", "--token", "--ui", "--cache", "--summarize", "--profile",
	"--global-deps", "--heap", "--affected", "--dry-run", "--dry")

// matchTurbo: turbo running tasks that are heavy (build, lint,
// typecheck, test), as `turbo run TASK` or `turbo TASK`. at is where
// turbo's own arguments begin in the whole line.
func matchTurbo(name string, args []string, at int) Command {
	rest := args[at:]
	if info(rest) {
		return light()
	}
	i := next(rest, 0, turboValued)
	if i == len(rest) || turboLight[rest[i]] {
		return light()
	}
	if rest[i] == "run" {
		i = next(rest, i+1, turboValued)
	}
	var tasks []string
	for ; i < len(rest); i = next(rest, i+1, turboValued) {
		task := rest[i]
		if _, after, ok := strings.Cut(task, "#"); ok {
			task = after
		}
		if heavyScript(task) {
			tasks = append(tasks, clip(rest[i]))
		}
	}
	if len(tasks) == 0 {
		return light()
	}
	c := heavy(strings.TrimSpace(name + " run " + strings.Join(tasks, " ")))
	c.turbo = at
	return c
}

// heavyBases are the names of scripts that build, check or test.
var heavyBases = set("build", "test", "tests", "typecheck", "type-check", "check-types", "types", "tsc", "lint",
	"eslint", "jest", "vitest", "check", "ci", "verify", "validate", "e2e", "coverage", "compile")

// lightFirst are the first words of scripts that develop, serve or
// start something, and run until stopped.
var lightFirst = set("dev", "develop", "serve", "start", "preview")

// heavyScript says whether a package's script of this name builds,
// checks or tests. Its words (split at ":", "-", "_" and ".") are
// matched whole: it is heavy when its part before a colon ("test:unit")
// is one of heavyBases, or its first word is build, test, lint,
// typecheck or compile ("build-all", "build:dev"); not when any word is
// watch ("build:watch") or its first word develops, serves or starts
// ("dev", "start:api").
func heavyScript(script string) bool {
	s := strings.ToLower(script)
	words := strings.FieldsFunc(s, func(r rune) bool { return r == ':' || r == '-' || r == '_' || r == '.' })
	if len(words) == 0 || slices.Contains(words, "watch") || lightFirst[words[0]] {
		return false
	}
	base, _, _ := strings.Cut(s, ":")
	if heavyBases[base] {
		return true
	}
	return slices.Contains([]string{"build", "test", "lint", "typecheck", "compile"}, words[0])
}

// heavyBins are the heavy commands a package runner may run by name.
var heavyBins = set("tsc", "jest", "vitest", "turbo")

var npmValued = set("-w", "--workspace", "--prefix", "--loglevel", "--userconfig", "--cache", "--registry", "-C")

// matchNpm: npm run SCRIPT, npm test, npm exec BIN.
func matchNpm(args []string) Command {
	if watchingAnywhere(args) {
		return light()
	}
	i := next(args, 0, npmValued)
	if i == len(args) {
		return light()
	}
	switch args[i] {
	case "run", "run-script", "rum", "urn":
		j := next(args, i+1, npmValued)
		if j < len(args) && heavyScript(args[j]) {
			return heavy("npm run " + clip(args[j]))
		}
	case "test", "t", "tst":
		return heavy("npm test")
	case "exec", "x":
		return matchExec("npm exec", args, i+1)
	}
	return light()
}

var execValued = set("-p", "--package", "-c", "--call", "-w", "--workspace", "-C", "--dir", "--filter", "-F")

// matchExec: a package runner's exec (npx, pnpm exec, pnpm dlx, yarn
// exec) of a heavy command, from the argument at.
func matchExec(runner string, args []string, at int) Command {
	j := next(args, at, execValued)
	if k := slices.Index(args[at:], "--"); j == len(args) && k >= 0 && at+k+1 < len(args) {
		// npm exec -- tsc: what follows "--" is the command.
		j = at + k + 1
	}
	if j == len(args) || !heavyBins[args[j]] {
		return light()
	}
	bin := args[j]
	var c Command
	if bin == "turbo" {
		c = matchTurbo(runner+" turbo", args, j+1)
	} else {
		c = Match(bin, args[j+1:])
		c.What = runner + " " + c.What
	}
	return c
}

var runnerValued = set("-F", "--filter", "--filter-prod", "-C", "--dir", "--workspace-concurrency", "--reporter",
	"--loglevel", "--test-pattern", "--changed-files-ignore-pattern", "--cwd")

// runnerLight are pnpm's and yarn's own commands that run no script.
var runnerLight = set("install", "i", "add", "remove", "rm", "uninstall", "un", "update", "up", "upgrade", "outdated",
	"list", "ls", "ll", "why", "link", "ln", "unlink", "store", "config", "c", "get", "set", "init", "publish", "pack",
	"audit", "import", "rebuild", "rb", "prune", "fetch", "env", "setup", "patch", "patch-commit", "server", "root",
	"bin", "licenses", "deploy", "doctor", "approve-builds", "self-update", "create", "help", "node", "info", "plugin",
	"npm", "cache", "constraints", "version", "explain", "dedupe", "stage", "global", "login", "logout", "tag", "team",
	"owner", "generate-lock-entry", "dlx-cache", "cat-file", "cat-index", "find-hash", "ignored-builds", "sbom")

// matchRunner: pnpm and yarn. `run SCRIPT`, `test`, a script or a heavy
// command by its name alone (`pnpm build`, `pnpm tsc`), `exec` and `dlx`
// of a heavy command, and their recursive and workspace forms.
func matchRunner(name string, args []string, at int) Command {
	if watchingAnywhere(args[at:]) {
		return light()
	}
	i := next(args, at, runnerValued)
	if i == len(args) {
		return light()
	}
	sub := args[i]
	switch sub {
	case "recursive", "multi", "m":
		return matchRunner(name, args, i+1)
	case "workspace":
		// yarn workspace NAME SCRIPT...
		if j := next(args, i+1, runnerValued); j < len(args) {
			return matchRunner(name, args, j+1)
		}
		return light()
	case "workspaces":
		// yarn workspaces run SCRIPT, yarn workspaces foreach ... run SCRIPT
		if k := slices.Index(args[i+1:], "run"); k >= 0 {
			if j := next(args, i+1+k+1, runnerValued); j < len(args) && heavyScript(args[j]) {
				return heavy(name + " workspaces run " + clip(args[j]))
			}
		}
		return light()
	case "run", "run-script":
		j := next(args, i+1, runnerValued)
		if j < len(args) && heavyScript(args[j]) {
			return heavy(name + " run " + clip(args[j]))
		}
		return light()
	case "test", "t", "tst":
		return heavy(name + " test")
	case "exec", "dlx", "x":
		return matchExec(name+" "+sub, args, i+1)
	}
	if runnerLight[sub] || (name == "yarn" && sub == "check") {
		return light()
	}
	if heavyBins[sub] {
		return matchExec(name, args, i)
	}
	if heavyScript(sub) {
		return heavy(name + " run " + clip(sub))
	}
	return light()
}

// Bounded is the environment and the line a heavy command runs with, and
// what it says of them: Node's heap held to heapMiB (none with heapMiB
// 0), but a higher heap the environment sets is left as it is, said;
// pnpm's workspaces one at a time unless set; turbo's tasks one at a time
// unless its line says how many.
func (c Command) Bounded(env, args []string, heapMiB int) ([]string, []string, []string) {
	env = slices.Clone(env)
	var notes []string
	if heapMiB > 0 {
		env, notes = heap(env, heapMiB)
	}
	for _, k := range []string{"npm_config_workspace_concurrency", "pnpm_config_workspace_concurrency"} {
		if !slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(strings.ToLower(e), k+"=") }) {
			env = append(env, k+"=1")
		}
	}
	args = slices.Clone(args)
	if c.turbo >= 0 && !slices.ContainsFunc(args[c.turbo:], func(a string) bool { return a == "--concurrency" || strings.HasPrefix(a, "--concurrency=") }) {
		at := len(args)
		if k := slices.Index(args[c.turbo:], "--"); k >= 0 {
			at = c.turbo + k
		}
		args = slices.Insert(args, at, "--concurrency=1")
	}
	return env, args, notes
}

// heap holds NODE_OPTIONS's --max-old-space-size to mib where it is not
// set; a size set is left as it is, and one above mib said.
func heap(env []string, mib int) ([]string, []string) {
	i := slices.IndexFunc(env, func(e string) bool { return strings.HasPrefix(e, "NODE_OPTIONS=") })
	if i < 0 {
		return append(env, "NODE_OPTIONS=--max-old-space-size="+strconv.Itoa(mib)), nil
	}
	words := strings.Fields(strings.TrimPrefix(env[i], "NODE_OPTIONS="))
	found := false
	var notes []string
	for j := 0; j < len(words); j++ {
		w := words[j]
		flag, value, eq := strings.Cut(w, "=")
		if flag != "--max-old-space-size" && flag != "--max_old_space_size" {
			continue
		}
		if !eq && j+1 < len(words) {
			value = words[j+1]
			words = slices.Delete(words, j+1, j+2)
		}
		found = true
		n, err := strconv.Atoi(value)
		switch {
		case err != nil || n <= 0:
			words[j] = "--max-old-space-size=" + strconv.Itoa(mib)
			notes = append(notes, "NODE_OPTIONS's --max-old-space-size "+strconv.Quote(value)+" is not a size: "+strconv.Itoa(mib)+" MiB in its place")
		case n > mib:
			words[j] = "--max-old-space-size=" + value
			notes = append(notes, "NODE_OPTIONS sets Node's heap to "+value+" MiB, above the build slots' "+strconv.Itoa(mib)+": left as it is")
		default:
			words[j] = "--max-old-space-size=" + value
		}
	}
	if !found {
		words = append(words, "--max-old-space-size="+strconv.Itoa(mib))
	}
	env[i] = "NODE_OPTIONS=" + strings.Join(words, " ")
	return env, notes
}
