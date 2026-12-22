package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"carman/internal/harness"
)

// ADR 0044: a note that adds detail to an entry stands beside it, and the
// entry shows where more is without being marked corrected or disputed.
func TestANoteCanAddToAnEntryWithoutCorrectingIt(t *testing.T) {
	laptop, worker, dreamer := newService(t)
	restore := strings.Fields(laptop.ok("", "note", "--kind", "fact", "--human", "user", "--global",
		"The staging database is restored from the nightly snapshot every Sunday at 03:00 UTC."))[1]
	out := worker.ok("", "note", "--kind", "fact", "--evidence", "read the restore job's script", "--adds-to", restore,
		"After the Sunday staging restore, scripts/anonymise.sh runs on the restored data.")
	added := strings.Fields(out)[1]
	expectContains(t, out, restore+" is now marked as added to", "It is not marked as corrected")

	got := laptop.ok("", "get", restore)
	expectContains(t, got, "fact, added to", "Added to by "+added, "03:00 UTC")
	if strings.Contains(got, "corrected in part") || strings.Contains(got, "disputed") || strings.Contains(got, "Flagged as wrong") {
		t.Errorf("an entry that was only added to reads as corrected:\n%s", got)
	}
	expectContains(t, laptop.ok("", "recall", "staging", "restore", "Sunday"), "fact, added to", "Added to by "+added)
	var entry struct{ Contradictions int }
	json.Unmarshal([]byte(laptop.ok("", "get", "--json", restore)), &entry)
	if entry.Contradictions != 0 {
		t.Errorf("an addition counts as a contradiction: %d", entry.Contradictions)
	}

	// Only one of the two, and never with --replaces.
	for _, both := range [][]string{{"--amends", restore, "--adds-to", restore}, {"--replaces", restore, "--adds-to", restore}} {
		if _, stderr, code := worker.run("", append(append([]string{"note", "--kind", "fact", "--evidence", "e"}, both...), "x")...); code == 0 || !strings.Contains(stderr, "Choose one") {
			t.Errorf("cmem note %v: exit %d, %s", both, code, stderr)
		}
	}

	// A note held as close to an entry is offered the addition as well.
	stdout, _, _ := laptop.run("", "note", "--kind", "fact", "--human", "user", "--global",
		"The staging database is restored from the nightly snapshot every Sunday at 03:00 UTC, by the restore job.")
	expectContains(t, stdout, "--adds-to ID")

	// The consolidation role can read a correction as an addition, in a run,
	// on the owner's word; reverting the run undoes it.
	fixed := worker.ok("", "note", "--kind", "fact", "--evidence", "the job's log", "--amends", restore,
		"The Sunday staging restore takes about forty minutes.")
	fixedID := strings.Fields(fixed)[1]
	expectContains(t, laptop.ok("", "get", restore), "corrected in part", "Corrected in part by "+fixedID)
	if _, stderr, code := worker.run("", "relabel", restore, "--run", "x", "nothing was corrected"); code == 0 || !strings.Contains(stderr, "may not") {
		t.Errorf("a working agent relabelled: exit %d, %s", code, stderr)
	}
	run := strings.Fields(dreamer.ok("", "consolidate", "start", "The owner: a note added detail and corrected nothing"))[1]
	out = dreamer.ok("", "relabel", restore, "--run", run, "--note", fixedID, "The owner says the note adds the duration and corrects nothing.")
	expectContains(t, out, "Relabelled:", "fact, added to", "Added to by "+fixedID, "consolidation run "+run+" found that it corrects nothing")
	expectContains(t, dreamer.ok("", "consolidate", "log", run), "marked "+restore+" as added to, not corrected: The owner says")
	dreamer.ok("", "consolidate", "revert", run, "the owner changed their mind")
	expectContains(t, laptop.ok("", "get", restore), "corrected in part", "Corrected in part by "+fixedID)
}

// memoryRules are the first harness's rules for the memory's commands a
// restricted routine may run (harness.MemoryCommands; ADR 0148, slice C7).
func memoryRules() []string {
	var rules []string
	for _, sub := range harness.MemoryCommands {
		rules = append(rules, "Bash(cmem "+sub+")", "Bash(cmem "+sub+" *)")
	}
	return rules
}

// ADR 0044: a routine that may run only the memory command can be given
// directories to read and MCP tools to call, and is told its limits. These
// are the flags the harness gets, in `cmem routine` and in agent-resume.
func TestARestrictedRoutineGetsExactlyWhatItIsAllowedAndIsToldSo(t *testing.T) {
	flagsFor := func(env map[string]string) []string {
		t.Helper()
		var out, errOut strings.Builder
		getenv := func(key string) string { return env[key] }
		if code := Run(context.Background(), []string{"routine", "--flags"}, getenv, nil, &out, &errOut); code != 0 {
			t.Fatalf("cmem routine --flags: exit %d: %s", code, errOut.String())
		}
		// What sh reads back from the printed line.
		words, err := exec.Command("sh", "-c", `eval "set -- $0"; printf '%s\0' "$@"`, out.String()).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(words), "\x00"), "\x00")
	}
	after := func(flags []string, name string) []string {
		i := slices.Index(flags, name)
		if i < 0 {
			return nil
		}
		var values []string
		for _, f := range flags[i+1:] {
			if strings.HasPrefix(f, "--") {
				break
			}
			values = append(values, f)
		}
		return values
	}

	flags := flagsFor(map[string]string{
		"CMEM_ROUTINE_READ":       "/etc/agent/definitions:/srv/more/",
		"CMEM_ROUTINE_MCP_TOOLS":  "mcp__tracker__get_issue, mcp__tracker__list_comments,Bash(rm *),Write",
		"CMEM_ROUTINE_MCP_CONFIG": "/etc/agent/mcp/mcp.json",
	})
	want := map[string][]string{
		"--permission-mode": {"dontAsk"},
		"--tools":           {"Bash,Read,Glob,Grep,ToolSearch"},
		"--allowedTools": append(memoryRules(), "Read(//etc/agent/definitions/**)", "Read(//srv/more/**)",
			"mcp__tracker__get_issue", "mcp__tracker__list_comments"),
		"--add-dir":    {"/etc/agent/definitions", "/srv/more"},
		"--mcp-config": {"/etc/agent/mcp/mcp.json"},
	}
	for name, values := range want {
		if got := after(flags, name); !slices.Equal(got, values) {
			t.Errorf("%s %v, want %v\nall: %q", name, got, values, flags)
		}
	}
	if !slices.Contains(flags, "--strict-mcp-config") {
		t.Errorf("other MCP servers are not shut out: %q", flags)
	}
	told := after(flags, "--append-system-prompt")
	if len(told) != 1 {
		t.Fatalf("the agent is not told its limits: %q", flags)
	}
	expectContains(t, told[0], "memory's commands, through Bash, with any arguments: `cmem recall`, `cmem get`", "`cmem relabel`.", "/etc/agent/definitions and /srv/more", "mcp__tracker__get_issue, mcp__tracker__list_comments",
		"Anything else is refused", "joined with `;`, `&&` or new lines", "refused whole, and none of it runs", "does not take a tool away")
	// The servers' definitions are loaded as they are asked for (ADR
	// new-routine-tools), and what is loaded is not thereby allowed.
	expectContains(t, told[0], "with ToolSearch (`select:mcp__tracker__get_issue,mcp__tracker__list_comments`)", "loading one does not let you call it")
	if strings.Contains(told[0], "rm *") || strings.Contains(told[0], "Write") {
		t.Errorf("a name that is not an MCP tool's widened what the agent is told it may do:\n%s", told[0])
	}

	// With nothing to read, Read stays for the harness's own long outputs,
	// and the agent is told only of the memory command.
	flags = flagsFor(map[string]string{})
	if after(flags, "--add-dir") != nil || slices.Contains(flags, "--mcp-config") || !slices.Equal(after(flags, "--allowedTools"), memoryRules()) {
		t.Errorf("a routine given nothing more got more: %q", flags)
	}
	if !slices.Equal(after(flags, "--tools"), []string{"Bash,Read,Glob,Grep"}) {
		t.Errorf("a routine with no MCP server was given more tools: %q", flags)
	}
	if told := after(flags, "--append-system-prompt"); len(told) != 1 || strings.Contains(told[0], "read the files") || strings.Contains(told[0], "ToolSearch") {
		t.Errorf("told %q", told)
	}

	// An agent with every tool is not told of limits it does not have.
	flags = flagsFor(map[string]string{"CMEM_ROUTINE_TOOLS": "all", "CMEM_ROUTINE_MCP_CONFIG": "/etc/agent/mcp/mcp.json"})
	if !slices.Equal(after(flags, "--permission-mode"), []string{"bypassPermissions"}) || slices.Contains(flags, "--append-system-prompt") ||
		!slices.Equal(after(flags, "--mcp-config"), []string{"/etc/agent/mcp/mcp.json"}) || slices.Contains(flags, "--strict-mcp-config") {
		t.Errorf("every tool: %q", flags)
	}

	// ADR 0117: a job with every tool may name its mode, given in place of
	// bypassPermissions and nothing else changed; a restricted one stays in
	// dontAsk whatever the mode says.
	flags = flagsFor(map[string]string{"CMEM_ROUTINE_TOOLS": "all", "CMEM_ROUTINE_PERMISSION_MODE": "auto"})
	if !slices.Equal(flags, []string{"--permission-mode", "auto"}) {
		t.Errorf("every tool, in auto: %q", flags)
	}
	for _, tools := range []string{"", "memory", "named"} {
		flags = flagsFor(map[string]string{"CMEM_ROUTINE_TOOLS": tools, "CMEM_ROUTINE_MEMORY": "on", "CMEM_ROUTINE_PERMISSION_MODE": "bypassPermissions"})
		if !slices.Equal(after(flags, "--permission-mode"), []string{"dontAsk"}) || slices.Contains(flags, "bypassPermissions") {
			t.Errorf("tools %q took the mode of an agent with every tool: %q", tools, flags)
		}
	}
}

// ADR 0044: every session is told what memory is not for, and so is the help.
func TestSessionsAreToldWhatMemoryIsNotFor(t *testing.T) {
	laptop, _, _ := newService(t)
	laptop.ok("", "note", "--kind", "preference", "--human", "user", "--global", "Answers open with the conclusion.")
	for _, text := range []string{
		hookContext(t, laptop, map[string]any{"hook_event_name": "SessionStart", "session_id": "s1", "cwd": t.TempDir()}),
		laptop.ok("", "help"),
	} {
		expectContains(t, strings.Join(strings.Fields(text), " "), "what would help another agent on another task", "instruction for one job or agent",
			"change that job's definition", "present state of a system", "ask the system", "the project's decision records")
	}
	expectContains(t, laptop.ok("", "help"), "--adds-to ID")
	expectContains(t, laptop.ok("", "help", "all"), "cmem relabel ID --run RUN")
}

// ADR 0044, measured 2026-11-25: a restricted routine can be given command
// prefixes that only read, set by the installation. Each is an allow rule
// beside the others and is named in what the agent is told; one that is not
// plainly a read is left out, and said.
func TestARestrictedRoutineCanBeGivenReadOnlyCommands(t *testing.T) {
	env := map[string]string{"CMEM_ROUTINE_COMMANDS": "gh pr view, gh  issue view,gh pr list, gh, gh pr, gh pr edit, gh api, " +
		"gh pr view --web, sh -c view, env gh pr view, gh pr view *, gh pr view; rm, GH PR VIEW, git log, gh pr view"}
	var out, errOut strings.Builder
	if code := Run(context.Background(), []string{"routine", "--flags"}, func(k string) string { return env[k] }, nil, &out, &errOut); code != 0 {
		t.Fatalf("cmem routine --flags: exit %d: %s", code, errOut.String())
	}
	words, err := exec.Command("sh", "-c", `eval "set -- $0"; printf '%s\0' "$@"`, out.String()).Output()
	if err != nil {
		t.Fatal(err)
	}
	flags := strings.Split(strings.TrimSuffix(string(words), "\x00"), "\x00")
	i := slices.Index(flags, "--allowedTools")
	j := slices.Index(flags, "--append-system-prompt")
	if i < 0 || j < 0 {
		t.Fatalf("flags: %q", flags)
	}
	want := append(memoryRules(), "Bash(gh pr view *)", "Bash(gh issue view *)", "Bash(gh pr list *)", "Bash(git log *)")
	if got := flags[i+1 : i+1+len(want)]; !slices.Equal(got, want) || strings.HasPrefix(flags[i+1+len(want)], "Bash(") {
		t.Errorf("allowed %q, want %q", flags[i+1:j], want)
	}
	expectContains(t, flags[j+1], "which only read", "`gh pr view`, `gh issue view`, `gh pr list`")
	for _, bad := range []string{`"gh"`, `"gh pr"`, `"gh pr edit"`, `"gh api"`, `"gh pr view --web"`, `"sh -c view"`, `"env gh pr view"`,
		`"gh pr view *"`, `"gh pr view; rm"`, `"GH PR VIEW"`} {
		if !strings.Contains(errOut.String(), bad+" is refused") {
			t.Errorf("%s was not said to be refused:\n%s", bad, errOut.String())
		}
	}
	if strings.Count(errOut.String(), "is refused") != 10 {
		t.Errorf("refused other than the ten:\n%s", errOut.String())
	}

	// An agent with every tool needs none of it.
	env["CMEM_ROUTINE_TOOLS"] = "all"
	out.Reset()
	Run(context.Background(), []string{"routine", "--flags"}, func(k string) string { return env[k] }, nil, &out, &errOut)
	if strings.Contains(out.String(), "gh pr view") {
		t.Errorf("every tool: %s", out.String())
	}
}

// ADR 0061: an agent held to named tools gets only what its entry names,
// with nothing given by default: not the memory command, and not the
// dispatcher's client beyond the commands named, even where the pod could
// message. Measured 2026-11-27 with the harness (2.1.326) and these flags
// for the surveyor: every form of `dispatcher improve` its routine uses ran,
// a heredoc into it among them; `dispatcher send`, `gh api`, `cmem`, `ls`,
// `dispatcher improvement` and a chain with `dispatcher send` in it were refused.
func TestAnAgentCanBeHeldToNamedToolsAndCommands(t *testing.T) {
	identity := t.TempDir() + "/token"
	if err := os.WriteFile(identity, []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}
	flagsFor := func(env map[string]string) ([]string, string) {
		t.Helper()
		var out, errOut strings.Builder
		if code := Run(context.Background(), []string{"routine", "--flags"}, func(k string) string { return env[k] }, nil, &out, &errOut); code != 0 {
			t.Fatalf("cmem routine --flags: exit %d: %s", code, errOut.String())
		}
		words, err := exec.Command("sh", "-c", `eval "set -- $0"; printf '%s\0' "$@"`, out.String()).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(words), "\x00"), "\x00"), errOut.String()
	}
	between := func(flags []string, from, to string) []string {
		i, j := slices.Index(flags, from), slices.Index(flags, to)
		if i < 0 || j < i {
			t.Fatalf("no %s before %s: %q", from, to, flags)
		}
		return flags[i+1 : j]
	}

	// The surveyor, as the trial's values have it.
	surveyor := map[string]string{"CMEM_ROUTINE_TOOLS": "named", "CMEM_ROUTINE_MEMORY": "off", "CMEM_ROUTINE_RUN": "dispatcher improve",
		"DISPATCHER_URL": "http://dispatcher:8379", "DISPATCHER_IDENTITY": identity}
	flags, said := flagsFor(surveyor)
	if got, want := between(flags, "--allowedTools", "--append-system-prompt"), []string{"Bash(dispatcher improve)", "Bash(dispatcher improve *)"}; !slices.Equal(got, want) {
		t.Errorf("allowed %q, want %q", got, want)
	}
	if !slices.Equal(between(flags, "--permission-mode", "--tools"), []string{"dontAsk"}) || said != "" {
		t.Errorf("flags %q, said %q", flags, said)
	}
	told := flags[slices.Index(flags, "--append-system-prompt")+1]
	expectContains(t, told, "with any subcommands and arguments: `dispatcher improve`", "Anything else is refused", "refused whole")
	if strings.Contains(told, "`cmem`") || strings.Contains(told, "for messages") {
		t.Errorf("the surveyor is told of what it was not given:\n%s", told)
	}

	// A directory it may write under (the harness's own memory, for an agent
	// given it): the file tools, held to that directory.
	flags, _ = flagsFor(map[string]string{"CMEM_ROUTINE_TOOLS": "named", "CMEM_ROUTINE_RUN": "ops deploy",
		"CMEM_ROUTINE_WRITE": "/var/lib/agent/conversations/memory"})
	if got := flags[slices.Index(flags, "--tools")+1]; got != "Bash,Read,Glob,Grep,Write,Edit" {
		t.Errorf("tools with a directory to write under: %s", got)
	}
	for _, rule := range []string{"Edit(//var/lib/agent/conversations/memory/**)", "Read(//var/lib/agent/conversations/memory/**)"} {
		if !slices.Contains(flags, rule) {
			t.Errorf("%s is not allowed: %q", rule, flags)
		}
	}
	if flags, _ = flagsFor(map[string]string{"CMEM_ROUTINE_TOOLS": "named", "CMEM_ROUTINE_RUN": "ops deploy"}); slices.Contains(strings.Split(flags[slices.Index(flags, "--tools")+1], ","), "Write") {
		t.Errorf("an agent with no directory to write under has the Write tool: %q", flags)
	}

	// Everything an entry may name, and what is not a command, said and left out.
	flags, said = flagsFor(map[string]string{"CMEM_ROUTINE_TOOLS": "named", "CMEM_ROUTINE_MEMORY": "on",
		"CMEM_ROUTINE_RUN":       "dispatcher improve, gh, sh -c x, dispatcher improve --all, dispatcher improve",
		"CMEM_ROUTINE_COMMANDS":  "gh pr view, gh pr edit",
		"CMEM_ROUTINE_MCP_TOOLS": "mcp__tracker__get_issue,Write", "CMEM_ROUTINE_MCP_CONFIG": "/etc/agent/mcp/mcp.json",
		"CMEM_ROUTINE_READ": "/etc/agent/routines"})
	want := append(memoryRules(), "Bash(gh pr view *)", "Bash(dispatcher improve)", "Bash(dispatcher improve *)",
		"Read(//etc/agent/routines/**)", "mcp__tracker__get_issue")
	if got := between(flags, "--allowedTools", "--add-dir"); !slices.Equal(got, want) {
		t.Errorf("allowed %q, want %q", got, want)
	}
	if !slices.Contains(flags, "--strict-mcp-config") {
		t.Errorf("other MCP servers are not shut out: %q", flags)
	}
	if got := between(flags, "--tools", "--allowedTools"); !slices.Equal(got, []string{"Bash,Read,Glob,Grep,ToolSearch"}) {
		t.Errorf("a named agent with an MCP server has the tools %q", got)
	}
	for _, bad := range []string{`CMEM_ROUTINE_RUN: "gh" is refused`, `CMEM_ROUTINE_RUN: "sh -c x" is refused`,
		`CMEM_ROUTINE_RUN: "dispatcher improve --all" is refused`, `CMEM_ROUTINE_COMMANDS: "gh pr edit" is refused`} {
		if !strings.Contains(said, bad) {
			t.Errorf("not said: %s\n%s", bad, said)
		}
	}

	// Nothing named: no shell at all, and Read for the harness's own outputs.
	flags, _ = flagsFor(map[string]string{"CMEM_ROUTINE_TOOLS": "named"})
	if !slices.Equal(between(flags, "--tools", "--allowedTools"), []string{"Read,Glob,Grep"}) {
		t.Errorf("nothing named: %q", flags)
	}

	// The dreamer's kind keeps the memory command and messages, as before.
	flags, _ = flagsFor(map[string]string{"DISPATCHER_URL": "http://dispatcher:8379", "DISPATCHER_IDENTITY": identity})
	if got := between(flags, "--allowedTools", "--append-system-prompt"); !slices.Equal(got, append(memoryRules(), "Bash(dispatcher peers)", "Bash(dispatcher peers *)", "Bash(dispatcher send)", "Bash(dispatcher send *)", "Bash(dispatcher reply)", "Bash(dispatcher reply *)", "Bash(dispatcher inbox)", "Bash(dispatcher inbox *)", "Bash(dispatcher message)", "Bash(dispatcher message *)")) {
		t.Errorf("memory: allowed %q", got)
	}
	// It may write to agents that name it, and is told to cite entries by ID
	// (ADR 0107).
	if i := slices.Index(flags, "--append-system-prompt"); i < 0 || i+1 >= len(flags) || !strings.Contains(flags[i+1], "by its ID rather than quote it") {
		t.Errorf("the dreamer is not told how to cite memory to another agent: %q", flags)
	}
	// An agent held to named tools with memory and `dispatcher send` is
	// told too; without memory it has nothing to cite, and is not.
	named := map[string]string{"CMEM_ROUTINE_TOOLS": "named", "CMEM_ROUTINE_MEMORY": "on", "CMEM_ROUTINE_RUN": "dispatcher send",
		"DISPATCHER_URL": "http://dispatcher:8379", "DISPATCHER_IDENTITY": identity}
	flags, _ = flagsFor(named)
	if i := slices.Index(flags, "--append-system-prompt"); i < 0 || !strings.Contains(flags[i+1], "by its ID rather than quote it") {
		t.Errorf("a named agent with memory and dispatcher send is not told how to cite memory: %q", flags)
	}
	named["CMEM_ROUTINE_MEMORY"] = "off"
	flags, _ = flagsFor(named)
	if i := slices.Index(flags, "--append-system-prompt"); i < 0 || strings.Contains(flags[i+1], "by its ID") {
		t.Errorf("an agent without memory is told how to cite it: %q", flags)
	}
}

// ADR 0089, measured 2026-12-03 with the harness itself
// (2.1.332): a restricted routine whose pod was given skills of the
// installation's has the Skill tool, without which no skill loads, and may
// read the files beside a skill where it lies and where it is linked; it
// is told so. One whose pod has none is started as before, and so is one
// with every tool.
func TestARestrictedRoutineHasItsPodsSkills(t *testing.T) {
	tree := t.TempDir()
	env := map[string]string{"AGENT_SKILLS_TREE": tree, "HOME": "/home/agent"}
	flagsOf := func() []string {
		t.Helper()
		var out, errOut strings.Builder
		if code := Run(context.Background(), []string{"routine", "--flags"}, func(k string) string { return env[k] }, nil, &out, &errOut); code != 0 {
			t.Fatalf("cmem routine --flags: exit %d: %s", code, errOut.String())
		}
		words, err := exec.Command("sh", "-c", `eval "set -- $0"; printf '%s\0' "$@"`, out.String()).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(words), "\x00"), "\x00")
	}
	// No skill laid out: as before.
	none := flagsOf()
	if i := slices.Index(none, "--tools"); i < 0 || strings.Contains(none[i+1], "Skill") || slices.ContainsFunc(none, func(f string) bool { return strings.HasPrefix(f, "Read(") }) {
		t.Fatalf("with no skill in the pod: %q", none)
	}
	if err := os.MkdirAll(filepath.Join(tree, "notify-the-owner"), 0o755); err != nil {
		t.Fatal(err)
	}
	flags := flagsOf()
	i, j := slices.Index(flags, "--tools"), slices.Index(flags, "--append-system-prompt")
	if i < 0 || j < 0 || flags[i+1] != "Bash,Read,Glob,Grep,Skill" {
		t.Fatalf("the tools of a restricted routine with skills: %q", flags)
	}
	for _, rule := range []string{"Bash(cmem recall *)", "Read(/" + tree + "/**)", "Read(//home/agent/.claude/skills/**)"} {
		if !slices.Contains(flags[:j], rule) {
			t.Errorf("no rule %s among %q", rule, flags[:j])
		}
	}
	expectContains(t, flags[j+1], "You may load the skills listed to you, with the Skill tool", "gives you no tool you do not have here")
	// What it had without skills is all still there, in its order.
	if k := slices.Index(none, "--append-system-prompt"); !slices.Equal(none[slices.Index(none, "--allowedTools")+1:k], flags[slices.Index(flags, "--allowedTools")+1:j-2]) {
		t.Errorf("the rules it had changed: %q, then %q", none, flags)
	}
	// Every tool: nothing to add.
	env["CMEM_ROUTINE_TOOLS"] = "all"
	if all := flagsOf(); !slices.Equal(all, []string{"--permission-mode", "bypassPermissions"}) {
		t.Errorf("an agent with every tool: %q", all)
	}
}

// M8: ADR 0148, slice C7: a restricted routine is held to the same
// commands of the memory and of messages on either harness. The first
// harness's rules (cmem routine's flags) name the memory's commands that
// read and write entries through its service and nothing more of the
// program, where they named all of it (`cmem *`); Codex's managed hook,
// given the allowance the chart lays for the same entry, lets each of
// them through and refuses the rest of the program alike.
func TestM8ARestrictedRoutineRunsTheSameCommandsOnEitherHarness(t *testing.T) {
	identity := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(identity, []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"DISPATCHER_URL": "http://dispatcher:8379", "DISPATCHER_IDENTITY": identity}
	var out, errOut strings.Builder
	if code := Run(context.Background(), []string{"routine", "--flags"}, func(k string) string { return env[k] }, nil, &out, &errOut); code != 0 {
		t.Fatalf("cmem routine --flags: exit %d: %s", code, errOut.String())
	}
	words, err := exec.Command("sh", "-c", `eval "set -- $0"; printf '%s\0' "$@"`, out.String()).Output()
	if err != nil {
		t.Fatal(err)
	}
	flags := strings.Split(strings.TrimSuffix(string(words), "\x00"), "\x00")
	var bash []string
	for _, f := range flags {
		if strings.HasPrefix(f, "Bash(") {
			bash = append(bash, f)
		}
	}
	permit, err := harness.ReadPermit([]byte(`{"restricted":{"memory":true,"messages":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	decide := func(line string) string {
		input, _ := json.Marshal(map[string]string{"command": line})
		return permit.Decide("Bash", input, "/", "/home/agent")
	}
	// Each of the first harness's rules, as a line, is let through by the hook.
	for _, rule := range bash {
		line := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(rule, "Bash("), ")"), " *") + " x"
		if why := decide(line); why != "" {
			t.Errorf("the first harness allows %s, and the hook refuses %q: %s", rule, line, why)
		}
	}
	for _, sub := range harness.MemoryCommands {
		if !slices.Contains(bash, "Bash(cmem "+sub+" *)") {
			t.Errorf("the first harness does not allow cmem %s: %q", sub, bash)
		}
	}
	// The rest of the program is refused on both.
	for _, line := range []string{"cmem import claude-code /tmp", "cmem routine /tmp/x.md", "cmem turn --message m", "cmem hook codex",
		"cmem scope /tmp", "cmem backup /tmp/x", "cmem serve", "cmem index", "dispatcher run --detach -- id", "dispatcher slot run -- id"} {
		if decide(line) == "" {
			t.Errorf("the hook lets %q through", line)
		}
		words := strings.Fields(line)
		for _, rule := range bash {
			if rule == "Bash("+words[0]+" *)" || rule == "Bash("+words[0]+" "+words[1]+" *)" {
				t.Errorf("the first harness allows %q by %s", line, rule)
			}
		}
	}
}

// M8: ADR 0148, slice C7: where no image's managed hook holds Codex (a
// person's machine, the transfer benchmark's trial pod), `cmem routine
// --flags --harness codex --rules FILE` gives a codex exec the managed
// hook as its own hooks, reading an allowance written to FILE, made from
// the same environment and the same reckoning as the first harness's
// flags: what one harness may run and read, the other may, and the rest
// of the program is refused on both.
func TestM8ARestrictedRoutineIsHeldAlikeWhereNoPodHoldsCodex(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "dispatcher"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	defs := filepath.Join(dir, "my defs")
	env := map[string]string{"CMEM_ROUTINE_READ": defs, "CMEM_ROUTINE_COMMANDS": "gh pr view", "PATH": "/nowhere:" + bin}
	getenv := func(k string) string { return env[k] }
	words := func(args ...string) []string {
		t.Helper()
		var out, errOut strings.Builder
		if code := Run(context.Background(), append([]string{"routine", "--flags"}, args...), getenv, nil, &out, &errOut); code != 0 {
			t.Fatalf("cmem routine --flags %q: exit %d: %s", args, code, errOut.String())
		}
		said, err := exec.Command("sh", "-c", `eval "set -- $0"; printf '%s\0' "$@"`, out.String()).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(said), "\x00"), "\x00")
	}
	rules := filepath.Join(dir, "allowance.json")
	codex := words("--harness", "codex", "--rules", rules)
	hook := shellQuote(filepath.Join(bin, "dispatcher")) + " hook codex --permit --rules " + shellQuote(rules)
	quoted, _ := json.Marshal(hook)
	want := []string{"--dangerously-bypass-hook-trust", "-c", "features.hooks=true", "-c", "features.unified_exec_tty=false", "-c", `web_search="disabled"`,
		"-c", `hooks.SessionStart=[{hooks=[{type="command",command=` + string(quoted) + `,timeout=10}]}]`,
		"-c", `hooks.PreToolUse=[{hooks=[{type="command",command=` + string(quoted) + `,timeout=10,onFailure="block"}]}]`}
	if !slices.Equal(codex, want) {
		t.Fatalf("the flags on Codex:\n got %q\nwant %q", codex, want)
	}
	raw, err := os.ReadFile(rules)
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(rules); info.Mode().Perm() != 0o600 {
		t.Errorf("the allowance's file is %v, want 0600", info.Mode().Perm())
	}
	var file struct {
		Restricted harness.PermitRestricted `json:"restricted"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if !file.Restricted.Memory || file.Restricted.Messages || !slices.Equal(file.Restricted.Read, []string{defs}) ||
		!slices.Equal(file.Restricted.Commands, []string{"gh pr view"}) || len(file.Restricted.Write) != 0 {
		t.Errorf("the allowance: %s", raw)
	}
	permit, err := harness.LoadPermit(rules)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(permit.LimitsText(), "cmem consolidate") {
		t.Errorf("the session is not told the memory's commands at its start: %s", permit.LimitsText())
	}
	decide := func(line string) string {
		input, _ := json.Marshal(map[string]string{"command": line})
		return permit.Decide("Bash", input, dir, "/home/agent")
	}
	// What the first harness's rules allow, the hook lets through: each
	// command, and reading the directories it may read.
	claude := words()
	for _, rule := range claude {
		switch {
		case strings.HasPrefix(rule, "Bash("):
			line := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(rule, "Bash("), ")"), " *") + " x"
			if why := decide(line); why != "" {
				t.Errorf("the first harness allows %s, and the hook refuses %q: %s", rule, line, why)
			}
		case strings.HasPrefix(rule, "Read(/"):
			path := strings.TrimSuffix(strings.TrimPrefix(rule, "Read(/"), "/**)")
			if why := decide("cat " + shellQuote(path+"/agents.yaml")); why != "" {
				t.Errorf("the first harness allows %s, and the hook refuses reading under it: %s", rule, why)
			}
		}
	}
	for _, line := range []string{"cmem import claude-code /tmp", "cmem routine /tmp/x.md", "cmem serve", "cat /etc/passwd", "gh pr merge 1", "dispatcher send owner hi"} {
		if decide(line) == "" {
			t.Errorf("the hook lets %q through", line)
		}
	}
	// Asked wrongly, it says so and writes nothing.
	for _, args := range [][]string{{"--harness", "codex"}, {"--harness", "other"}} {
		var out, errOut strings.Builder
		if code := Run(context.Background(), append([]string{"routine", "--flags"}, args...), getenv, nil, &out, &errOut); code == 0 {
			t.Errorf("cmem routine --flags %q ended well: %s", args, out.String())
		}
	}
	// Where root's requirements run the managed hooks alone, Codex drops
	// the session's own: it would run unheld, so none is started.
	was := harness.RequirementsFile
	harness.RequirementsFile = filepath.Join(dir, "requirements.toml")
	if err := os.WriteFile(harness.RequirementsFile, []byte("allow_local = false\nallow_managed_hooks_only = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var held, heldErr strings.Builder
	if code := Run(context.Background(), []string{"routine", "--flags", "--harness", "codex", "--rules", rules}, getenv, nil, &held, &heldErr); code == 0 ||
		!strings.Contains(heldErr.String(), "managed hooks alone") {
		t.Errorf("under managed hooks only: exit %d, %s%s", code, held.String(), heldErr.String())
	}
	harness.RequirementsFile = was
	env["PATH"] = "/nowhere"
	var out, errOut strings.Builder
	if code := Run(context.Background(), []string{"routine", "--flags", "--harness", "codex", "--rules", rules}, getenv, nil, &out, &errOut); code == 0 ||
		!strings.Contains(errOut.String(), "no dispatcher on PATH") {
		t.Errorf("with no dispatcher on PATH: exit %d, %s", code, errOut.String())
	}
	// With every tool there is nothing to hold.
	env["CMEM_ROUTINE_TOOLS"] = "all"
	if got := words("--harness", "codex", "--rules", filepath.Join(dir, "none.json")); len(got) != 1 || got[0] != "" {
		t.Errorf("with every tool: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "none.json")); err == nil {
		t.Error("with every tool an allowance was written")
	}
}
