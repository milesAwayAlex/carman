{{- /* What every pod of this chart carries, whatever it is for. */ -}}

{{- /* Labels the installation asks for, beside a pod's own. */ -}}
{{- define "pod.labels" -}}
{{- with .Values.podLabels }}{{ toYaml . }}{{- end }}
{{- end -}}

{{- /* Which nodes the pods may run on. */ -}}
{{- define "pod.placement" -}}
{{- with .Values.nodeSelector }}
nodeSelector:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.tolerations }}
tolerations:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end -}}

{{- /* Where warm images are kept (ADR 0041): agent.warm.repository, or
agent.image's own repository. */ -}}
{{- define "warm.repository" -}}
{{- $image := required "agent.image is required" .Values.agent.image }}
{{- $repository := .Values.agent.warm.repository | default (regexReplaceAll ":[^:/]+$" (regexReplaceAll "@.*$" $image "") "") }}
{{- $host := index (splitList "/" $repository) 0 }}
{{- if not (or (contains "." $host) (contains ":" $host) (eq $host "localhost")) }}
{{- fail (printf "agent.warm needs a registry: %s names none (set agent.warm.repository)" $repository) }}
{{- end }}
{{- $repository }}
{{- end -}}

{{- /* The image an agent's job starts from, and when it is pulled: the warm
image, asked for at each start since its tag moves, or agent.image. */ -}}
{{- define "agent.jobImage" -}}
image: {{ include "agent.jobImageName" . }}
imagePullPolicy: {{ ternary "Always" "IfNotPresent" (default false .Values.agent.warm.enabled) }}
{{- end -}}

{{- /* The image a standing or attended agent's pod runs: the warm image
where the harness's versions are vetted (ADR 0176), so
that it takes the promoted version at its next start; agent.image
otherwise. */ -}}
{{- define "agent.standingImage" -}}
{{- if (include "harness.vetting" .) -}}
{{ include "agent.jobImage" . }}
{{- else -}}
image: {{ required "agent.image is required" .Values.agent.image }}
imagePullPolicy: IfNotPresent
{{- end }}
{{- end -}}

{{- /* "on" where the harness's versions are vetted before pods get them
(agent.harness.vetting, ADR 0176), checked; nothing
otherwise. */ -}}
{{- define "harness.vetting" -}}
{{- $v := ((.Values.agent.harness | default dict).vetting | default dict) }}
{{- if $v.enabled }}
{{- if not .Values.agent.warm.enabled }}{{ fail "agent.harness.vetting needs the warm job (agent.warm.enabled), which builds the candidate" }}{{ end }}
{{- if not .Values.dispatcher.enabled }}{{ fail "agent.harness.vetting needs the dispatcher, which vets the candidate" }}{{ end }}
{{- $ok := false }}
{{- range .Values.agents }}{{ if and (eq (toString .name) (toString $v.agent)) (eq (toString (.lifecycle | default "")) "sessions") }}{{ $ok = true }}{{ end }}{{ end }}
{{- range .Values.agents }}{{ if eq (toString .name) "agent-warm" }}{{ fail "agent.harness.vetting: an agent is named agent-warm, the warm job's name to the dispatcher, which alone reports the harness's candidates" }}{{ end }}{{ end }}
{{- if not $ok }}{{ fail (printf "agent.harness.vetting.agent: %q is not an agent with lifecycle: sessions, whose task runs the vetting" (toString $v.agent)) }}{{ end }}
{{- if not (regexMatch "^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$" (toString ($v.candidateTag | default "candidate"))) }}{{ fail "agent.harness.vetting.candidateTag is a tag's name" }}{{ end }}
{{- if eq (toString ($v.candidateTag | default "candidate")) (toString .Values.agent.warm.tag) }}{{ fail "agent.harness.vetting.candidateTag is the tag pods start from (agent.warm.tag)" }}{{ end }}
{{- if hasSuffix (printf ":%s" (toString ($v.candidateTag | default "candidate"))) (toString .Values.agent.image) }}{{ fail "agent.harness.vetting.candidateTag is agent.image's own tag, which the candidate would overwrite" }}{{ end }}
{{- $checkRows := false }}
{{- range ($v.rows | default (list "check")) }}{{ if ne (toString .) "smoke" }}{{ $checkRows = true }}{{ end }}{{ end }}
{{- if and $checkRows (not (and .Values.egress.enabled .Values.egress.model.trials.enabled)) }}{{ fail "agent.harness.vetting: its rows run trials, some with the model, through the meter for trials (egress.model.trials.enabled); without it every candidate would be held" }}{{ end }}
on
{{- end }}
{{- end -}}

{{- /* The harness's vetting as the dispatcher reads it
(DISPATCHER_HARNESS_VETTING). */ -}}
{{- define "harness.vettingJson" -}}
{{- $v := .Values.agent.harness.vetting }}
{{- $trialModel := "" }}
{{- if and .Values.egress.enabled .Values.egress.model.trials.enabled }}{{ $trialModel = printf "http://egress.%s.svc:%v" .Release.Namespace .Values.egress.model.trials.port }}{{ end }}
{{- $out := dict "agent" (toString $v.agent) "tier" (toString ($v.tier | default "check")) "budget" (int64 ($v.budget | default 3000000)) "deadline" (toString ($v.deadline | default "6h"))
    "parallel" (int ($v.parallel | default 2)) "behindAfter" (toString ($v.behindAfter | default "168h")) "repository" (toString ($v.repository | default ""))
    "trialModel" $trialModel "warmClass" "agent-warm" "registry" (toString (.Values.agent.warm.pushRegistry | default "")) "insecure" (.Values.agent.warm.insecure | default false) "rows" ($v.rows | default list) }}
{{- toJson $out }}
{{- end -}}

{{- define "agent.jobImageName" -}}
{{- if .Values.agent.warm.enabled -}}
{{ include "warm.repository" . }}:{{ .Values.agent.warm.tag }}
{{- else -}}
{{ required "agent.image is required" .Values.agent.image }}
{{- end }}
{{- end -}}

{{- /* The image an agent's pod runs, for it to know: AGENT_IMAGE. Given
the root and whether the pod is a standing one. */ -}}
{{- define "agent.imageEnv" -}}
- name: AGENT_IMAGE
  value: {{ ternary (required "agent.image is required" .root.Values.agent.image) (include "agent.jobImageName" .root) (and .standing (not (include "harness.vetting" .root))) | quote }}
{{- end -}}

{{- /* Tools of the harness no agent of this installation is given
(agent.deniedTools, ADR 0084): names only,
which agent_setup writes as deny rules in the harness's settings. */ -}}
{{- define "agent.deniedTools" -}}
{{- with .Values.agent.deniedTools }}
{{- if not (kindIs "slice" .) }}{{ fail "agent.deniedTools is a list of tools' names" }}{{ end }}
{{- range . }}
{{- if not (regexMatch "^[A-Za-z][A-Za-z0-9_-]*$" (toString .)) }}{{ fail (printf "agent.deniedTools: %q is not a tool's name (a name only: no rule in brackets)" (toString .)) }}{{ end }}
{{- end }}
- name: AGENT_DENIED_TOOLS
  value: {{ join "," . | quote }}
{{- end }}
{{- end -}}

{{- /* The harness's permission rules of the installation (agent.permissions)
and of the agent's own entry (its permissions), added to them (ADR
0126): AGENT_PERMISSIONS, as JSON, which agent_setup merges
into the harness's settings in the home. Given the root and the entry (none
for the dreamer). A restricted routine (a job whose tools are not all, the
dreamer, the platform's own templates) is given the deny rules only: an
allow rule would widen what it may do (ADR 0061), and one on its own entry
is refused. Nothing where no rule is named. */ -}}
{{- define "agent.permissions" -}}
{{- $allow := list }}{{ $deny := list }}
{{- $entry := .agent | default dict }}
{{- $restricted := true }}
{{- with .agent }}{{ $restricted = and (not .interactive) (ne (toString (.tools | default "memory")) "all") }}{{ end }}
{{- range $i, $given := list (dict "who" "agent.permissions" "p" .root.Values.agent.permissions) (dict "who" (printf "agent %s: permissions" (toString (get $entry "name"))) "p" (get $entry "permissions")) }}
{{- with $given.p }}
{{- if not (kindIs "map" .) }}{{ fail (printf "%s is a map of allow and deny, each a list of the harness's rules" $given.who) }}{{ end }}
{{- range $k, $_ := . }}{{ if not (has $k (list "allow" "deny")) }}{{ fail (printf "%s: %s is not allow or deny" $given.who $k) }}{{ end }}{{ end }}
{{- range $k := list "allow" "deny" }}
{{- $rules := get $given.p $k | default list }}
{{- if and $rules (not (kindIs "slice" $rules)) }}{{ fail (printf "%s.%s is a list of the harness's rules" $given.who $k) }}{{ end }}
{{- range $rules }}
{{- if not (and (kindIs "string" .) (regexMatch "^([A-Za-z][A-Za-z0-9_-]*|mcp__[A-Za-z0-9_-]+__\\*)(\\([^\\x00-\\x1f]+\\))?$" .)) }}{{ fail (printf "%s.%s: %q is not a rule of the harness (a tool's name, alone or with what it is held to in brackets: Bash(gh pr edit *))" $given.who $k (toString .)) }}{{ end }}
{{- $rule := . }}{{ $spec := regexReplaceAll "^[^(]*\\((.*)\\)$" . "${1}" }}
{{- /* What a rule is held to is one pair of brackets, the brackets within
it paired: Bash(x) y(z) is not one rule. */ -}}
{{- if contains "(" . }}{{ $depth := 0 }}
{{- range splitList "" $spec }}{{ if eq . "(" }}{{ $depth = add1 $depth }}{{ else if eq . ")" }}{{ $depth = sub $depth 1 }}{{ if lt $depth 0 }}{{ fail (printf "%s.%s: %q is not a rule of the harness: a bracket in what it is held to closes one it did not open" $given.who $k $rule) }}{{ end }}{{ end }}{{ end }}
{{- if ne $depth 0 }}{{ fail (printf "%s.%s: %q is not a rule of the harness: a bracket in what it is held to is not closed" $given.who $k $rule) }}{{ end }}
{{- end }}
{{- /* An allow rule never allows every use of a tool (ADR
0126): a name alone only for one MCP tool, and what it is
held to begins with a literal word (after WebFetch's domain:), not a
wildcard, a space or a colon, and is more than wildcards and path signs.
A deny rule may be as broad as it likes. */ -}}
{{- if eq $k "allow" }}
{{- if not (contains "(" .) }}
{{- if not (regexMatch "^mcp__[A-Za-z0-9_-]+__[A-Za-z0-9_-]+$" .) }}{{ fail (printf "%s.allow: %q would allow every use of a tool (or of an MCP server's tools); an allow rule is held to a use of it in brackets (Bash(gh pr edit *)) or names one MCP tool (mcp__SERVER__TOOL). A deny rule may be broad" $given.who .) }}{{ end }}
{{- else }}{{ $held := trimPrefix "domain:" $spec }}
{{- if or (regexMatch "^[*: ]" $held) (not (regexMatch "[A-Za-z0-9]" $held)) }}{{ fail (printf "%s.allow: %q would allow any use of the tool: what it is held to begins with a wildcard, a space or a colon, or is only wildcards and path signs; an allow rule begins with a literal word (Bash(gh pr edit *)). A deny rule may be broad" $given.who .) }}{{ end }}
{{- end }}
{{- end }}
{{- end }}
{{- if eq $k "allow" }}{{ $allow = concat $allow $rules }}{{ else }}{{ $deny = concat $deny $rules }}{{ end }}
{{- end }}
{{- if and $i $restricted (get $given.p "allow") }}{{ fail (printf "%s.allow: a restricted routine (tools: memory or named, ADR 0061) is held to what its tools name, which an allow rule would widen; its entry may deny, not allow" $given.who) }}{{ end }}
{{- end }}
{{- end }}
{{- $rules := dict }}
{{- if and $allow (not $restricted) }}{{ $_ := set $rules "allow" (uniq $allow) }}{{ end }}
{{- with $deny }}{{ $_ := set $rules "deny" (uniq .) }}{{ end }}
{{- with $rules }}
- name: AGENT_PERMISSIONS
  value: {{ toJson . | quote }}
{{- end }}
{{- end -}}

{{- /* The regenerable caches held to a size (ADR 0124): nothing
where agent.caches.bound is unset. */}}
{{- define "agent.caches" -}}
{{- with .Values.agent.caches }}
{{- with .bound }}
{{- if not (regexMatch "^[0-9]+(\\.[0-9]+)?(Ki|Mi|Gi|Ti|K|M|G|T)?$" (toString .)) }}{{ fail (printf "agent.caches.bound: %q is not a size (4Gi)" (toString .)) }}{{ end }}
{{- if regexMatch "^0+(\\.0+)?[A-Za-z]*$" (toString .) }}{{ fail (printf "agent.caches.bound: %q is nothing (4Gi)" (toString .)) }}{{ end }}
- name: AGENT_CACHE_BOUND
  value: {{ . | quote }}
{{- end }}
{{- if .bound }}
{{- range $k, $v := dict "keep" .keep "every" .every }}{{ if and $v (not (regexMatch "^([0-9]+(\\.[0-9]+)?(ns|us|ms|s|m|h))+$" (toString $v))) }}{{ fail (printf "agent.caches.%s: %q is not a duration (1h)" $k (toString $v)) }}{{ end }}{{ if and $v (regexMatch "^(0+(\\.0+)?(ns|us|ms|s|m|h))+$" (toString $v)) }}{{ fail (printf "agent.caches.%s: %q is no time (1h)" $k (toString $v)) }}{{ end }}{{ end }}
- name: AGENT_CACHE_KEEP
  value: {{ .keep | default "1h" | quote }}
- name: AGENT_CACHE_EVERY
  value: {{ .every | default "1h" | quote }}
{{- end }}
{{- end }}
{{- end }}

{{- /* The node's build slots (ADR 0133), for every
agent's pod: nothing where none are kept or there is no dispatcher. The
image's wrapper of the heavy commands is put first on PATH by agent-env
where AGENT_BUILD_SLOTS is set; the node is the pod's, which slots are
counted by. */}}
{{- define "agent.buildSlots" -}}
{{- with .Values.agent.buildSlots }}
{{- include "buildSlots.check" . }}
{{- if and $.Values.dispatcher.enabled (gt (int64 .count) 0) }}
- name: AGENT_BUILD_SLOTS
  value: {{ int64 .count | quote }}
- name: AGENT_NODE
  valueFrom:
    fieldRef:
      fieldPath: spec.nodeName
- name: BUILD_SLOT_UNREACHABLE
  value: {{ .unreachable | default "30s" | quote }}
- name: BUILD_SLOT_OUTAGE
  value: {{ .outage | default "10m" | quote }}
- name: BUILD_SLOT_NODE_HEAP
  value: {{ int64 .nodeHeapMiB | quote }}
{{- end }}
{{- end }}
{{- end }}

{{- /* agent.buildSlots's values, refused where they are not what they say. */}}
{{- define "buildSlots.check" -}}
{{- if not (regexMatch "^[0-9]+$" (toString .count)) }}{{ fail (printf "agent.buildSlots.count is how many heavy commands run at once on a node (2), 0 for none: %v" .count) }}{{ end }}
{{- if not (regexMatch "^[0-9]+$" (toString .nodeHeapMiB)) }}{{ fail (printf "agent.buildSlots.nodeHeapMiB is a count of MiB (3072), 0 for no bound: %v" .nodeHeapMiB) }}{{ end }}
{{- if and .mode (not (has (toString .mode) (list "off" "record" "on"))) }}{{ fail (printf "agent.buildSlots.mode is off, record or on: %q" (toString .mode)) }}{{ end }}
{{- range $k, $v := dict "lease" .lease "maxHold" .maxHold "unreachable" .unreachable "outage" .outage }}{{ if and $v (not (regexMatch "^([0-9]+(\\.[0-9]+)?(ns|us|ms|s|m|h))+$" (toString $v))) }}{{ fail (printf "agent.buildSlots.%s: %q is not a duration (90s)" $k (toString $v)) }}{{ end }}{{ end }}
{{- if and .lease (regexMatch "^([0-5](\\.[0-9]+)?s|[0-9]+(\\.[0-9]+)?(ns|us|ms))$" (toString .lease)) }}{{ fail (printf "agent.buildSlots.lease: %q is too short to be renewed in; several seconds at least (90s)" (toString .lease)) }}{{ end }}
{{- end }}

{{- /* The harness is not to change a session's model by itself
(agent.noModelFallback, ADR 0090): where it would
put a session on another model than the one asked for, it ends the turn
on an error that says so. For every agent's harness. */ -}}
{{- define "agent.noModelFallback" -}}
{{- with .Values.agent.noModelFallback }}
{{- if not (kindIs "bool" .) }}{{ fail "agent.noModelFallback is true or false" }}{{ end }}
- name: CLAUDE_CODE_NO_MODEL_FALLBACK
  value: "1"
{{- end }}
{{- end -}}

{{- /* What every agent's harness is told at each start, whatever the
installation says (ADR 0156; an env that sets it fails the
render, agent.podspec): a job's, a lifecycle session's,
a standing pod's and the dreamer's; a child-harness has its pod's
environment. CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG (2.1.339) is not here:
no start of the harness 2.1.348 that the pods make could be brought to
the check it turns off, so its effect could not be shown; the meter's
fixed answer to the account's profile keeps the check from having an
account to compare. */ -}}
{{- define "agent.harnessEnv" -}}
# A routine that sends its notice directly uses the same commands as the dispatcher.
- name: DISPATCHER_NOTICE_SHORT_ANSWERS
  value: {{ ternary "on" "off" (ne .Values.dispatcher.notices.shortAnswers false) | quote }}
# Claude Code 2.1.337 and later end a headless turn in auto mode as an
# error (is_error, exit 1) when an action got no verdict from auto mode's
# check (its call refused at an account's limit, say), where before the
# action was refused and the turn went on: a lifecycle task's turn would be
# recorded failed, tried again and escalated. This keeps the refusal
# (tried on 2.1.348).
- name: CLAUDE_CODE_DISABLE_UNCHECKED_ACTIONS_ERROR
  value: "1"
{{- with ((.Values.agent.harness | default dict).smallModel | default "" | toString) }}
{{- if not (regexMatch "^[a-z0-9][a-z0-9.-]{2,63}$" .) }}{{ fail (printf "agent.harness.smallModel: %q is not a model's name" .) }}{{ end }}
# The model the harness asks for its own background requests (ADR
# 0176): the installation's, not the harness's choice.
- name: ANTHROPIC_DEFAULT_HAIKU_MODEL
  value: {{ . | quote }}
{{- end }}
{{- end -}}

{{- /* The installation's minimum version of the harness
(agent.harness.minimumVersion, ADR 0173), for every
agent's pod, the dreamer's and the warm job's: HARNESS_MINIMUM_VERSION,
which agent_setup writes as the harness's minimumVersion setting and the
warm job builds at least. Nothing where it is empty. */ -}}
{{- define "agent.harnessMinimum" -}}
{{- with ((.Values.agent.harness | default dict).minimumVersion | default "" | toString) }}
{{- if not (regexMatch "^[0-9]+\\.[0-9]+\\.[0-9]+$" .) }}{{ fail (printf "agent.harness.minimumVersion: %q is not a version of the harness (such as 2.1.356)" .) }}{{ end }}
# The harness's version is held at this at least (ADR 0173).
- name: HARNESS_MINIMUM_VERSION
  value: {{ . | quote }}
{{- end }}
{{- end -}}

{{- /* The tiers (ADR 0106), checked, as JSON for the pods
(AGENT_TIERS) and the dispatcher (DISPATCHER_TIERS); nothing where there
are none. A tier names its harness (ADR 0148, decision 1): claude where
it names none, or codex, which needs the installation's Codex account
(egress.codex.enabled, decision 2); its effort is one its harness takes,
and its name starts with no vendor's model prefix (files/harness.json,
which internal/harness embeds too). Its else, where it names one, is
another tier of the installation's on the other harness (ADR 0148,
decision 12, slice C8). The definition's other places that
name a tier are checked for its harness first (harness.check). */ -}}
{{- define "tiers.json" -}}
{{- $seam := .Files.Get "files/harness.json" | fromJson }}
{{- $out := dict }}
{{- $tiers := include "tiers.entries" . | fromJson }}
{{- range $name, $t := $tiers }}
{{- $prefixed := false }}{{ range $seam.modelPrefixes }}{{ if hasPrefix . $name }}{{ $prefixed = true }}{{ end }}{{ end }}
{{- if or (not (regexMatch "^[a-z][a-z0-9-]{0,31}$" $name)) $prefixed }}{{ fail (printf "tiers: %q is not a tier's name (a short lowercase word, not a model's: none of %s first)" $name (join ", " $seam.modelPrefixes)) }}{{ end }}
{{- if not (kindIs "map" $t) }}{{ fail (printf "tiers.%s is {model: MODEL, effort: LEVEL, harness: claude|codex, else: TIER}" $name) }}{{ end }}
{{- range $k, $_ := $t }}{{ if not (has $k (list "model" "effort" "harness" "else" "split")) }}{{ fail (printf "tiers.%s: %s says nothing; a tier is a model, an effort, a harness and the tier that takes its work when its provider refuses (else)" $name $k) }}{{ end }}{{ end }}
{{- if not (regexMatch "^[A-Za-z0-9][][A-Za-z0-9._:-]*$" (toString ($t.model | default ""))) }}{{ fail (printf "tiers.%s: model %q is not a model's name" $name (toString ($t.model | default ""))) }}{{ end }}
{{- if hasKey $tiers (toString $t.model) }}{{ fail (printf "tiers.%s: model %q is a tier's name; a tier names a model" $name (toString $t.model)) }}{{ end }}
{{- $h := toString ($t.harness | default "claude") }}
{{- if not (hasKey $seam.efforts $h) }}{{ fail (printf "tiers.%s: harness %q is not one of %s" $name $h (join ", " (keys $seam.efforts | sortAlpha))) }}{{ end }}
{{- with $t.effort }}{{ if not (has (toString .) (index $seam.efforts $h)) }}{{ fail (printf "tiers.%s: effort %q is not one the %s harness takes: %s" $name (toString .) $h (join ", " (index $seam.efforts $h))) }}{{ end }}{{ end }}
{{- if and (eq $h "codex") (not (dig "codex" "enabled" false ($.Values.egress | default dict))) }}{{ fail (printf "tiers.%s: harness codex, and the installation has no Codex account (egress.codex.enabled; ADR 0148, decision 2)" $name) }}{{ end }}
{{- $entry := dict "model" (toString $t.model) "effort" ($t.effort | default "") }}
{{- if $t.harness }}{{ $_ := set $entry "harness" $h }}{{ end }}
{{- with $t.else }}
{{- $e := index $tiers (toString .) }}
{{- if not (kindIs "map" $e) }}{{ fail (printf "tiers.%s: else %q is no tier of the installation's" $name (toString .)) }}{{ end }}
{{- if eq (toString ($e.harness | default "claude")) $h }}{{ fail (printf "tiers.%s: else %s is on the %s harness too; the tier that takes its work when its provider refuses is on the other (ADR 0148, decision 12)" $name (toString .) $h) }}{{ end }}
{{- $_ := set $entry "else" (toString .) }}
{{- end }}
{{- if hasKey $t "split" }}
{{- $p := $t.split }}
{{- if not (and (kindIs "map" $p) (eq (len $p) 2) (kindIs "string" $p.tier) (hasKey $tiers $p.tier) (ne $name $p.tier)) }}{{ fail (printf "tiers.%s: split needs another tier of the installation and a share" $name) }}{{ end }}
{{- $share := float64 $p.share }}
{{- if not (and (gt $share 0.0) (lt $share 1.0)) }}{{ fail (printf "tiers.%s: split share must be strictly between 0 and 1" $name) }}{{ end }}
{{- $_ := set $entry "split" (dict "tier" $p.tier "share" $share) }}
{{- end }}
{{- $_ := set $out $name $entry }}
{{- end }}
{{- include "harness.check" . }}
{{- if $out }}{{ toJson $out }}{{ end }}
{{- end -}}

{{- /* Where the definition names a tier of a harness other than the first,
a start of a kind not built on it is refused at the render, by the seam's
list (files/harness.json, ADR 0148, decision 1), with its reason: an
agent's model or ladder (a standing session, an attended conversation, a
task's session or a job, restricted or under deny rules, with plugins, in
a mode the harness has no counterpart for), the dreamer's ladders, the
queue's model and strongest. An entry's permissionModeFor names tiers and
says bypassPermissions (decision 9). And the strongest (queue.strongest,
else the tier hard) is a tier or a tier's model. */ -}}
{{- define "harness.check" -}}
{{- $seam := .Files.Get "files/harness.json" | fromJson }}
{{- /* harness.trying: kinds of start of the list that a trial starts
anyway, for a trial of the slice that builds them (ADR 0148; the
dispatcher is told them too). Each is a start the list has, and only a
trial's release (trial, which scripts/trial.sh sets and scripts/deploy.sh
holds false) tries any. */}}
{{- $trying := (.Values.harness | default dict).trying | default list }}
{{- if not (kindIs "slice" $trying) }}{{ fail "harness.trying is a list of kinds of start (ADR 0148)" }}{{ end }}
{{- if and $trying (not (eq (toString .Values.trial) "true")) }}{{ fail (printf "harness.trying (%s) is for a trial's release only (trial: true, which scripts/trial.sh sets): an installation starts only what is built (ADR 0148)" (join ", " $trying)) }}{{ end }}
{{- $starts := list }}
{{- range $seam.notBuilt }}{{ $starts = append $starts .start }}{{ end }}
{{- range $trying }}{{ if not (has (toString .) $starts) }}{{ fail (printf "harness.trying: %q is no kind of start the harness seam's list refuses (%s)" (toString .) (join ", " ($starts | uniq))) }}{{ end }}{{ end }}
{{- $_ := set $seam "trying" $trying }}
{{- $tiers := include "tiers.entries" . | fromJson }}
{{- $codex := list }}
{{- range $name, $t := $tiers }}{{ if and (kindIs "map" $t) (eq (toString ($t.harness | default "")) "codex") }}{{ $codex = append $codex $name }}{{ end }}{{ end }}
{{- $deny := .Values.agent.deniedTools | default list }}
{{- with .Values.agent.permissions }}{{ if kindIs "map" . }}{{ $deny = or $deny (.deny | default list) }}{{ end }}{{ end }}
{{- range $a := (.Values.agents | default list) }}
{{- if kindIs "map" $a }}
{{- $who := printf "agent %s" (toString $a.name) }}
{{- $release := $a.permissionModeFor | default dict }}
{{- if not (kindIs "map" $release) }}{{ fail (printf "%s: permissionModeFor is {TIER: bypassPermissions}, the tiers whose sessions run in bypass though its mode is auto (ADR 0148, decision 9)" $who) }}{{ end }}
{{- range $tier, $mode := $release }}
{{- if not (hasKey $tiers $tier) }}{{ fail (printf "%s: permissionModeFor names %q, which is no tier of the installation's (%s)" $who $tier (join ", " (keys $tiers | sortAlpha))) }}{{ end }}
{{- if ne (toString $mode) "bypassPermissions" }}{{ fail (printf "%s: permissionModeFor.%s is %q; its only value is bypassPermissions (ADR 0148, decision 9)" $who $tier (toString $mode)) }}{{ end }}
{{- end }}
{{- $models := $a.models | default list }}
{{- if and (not $a.interactive) (not $models) }}{{ $models = list "scoped" }}{{ end }}
{{- $names := concat (compact (list (toString ($a.model | default "")))) $models }}
{{- /* An entry whose work is sessions runs each routine as a session's
first turn, whose conversation is on the session's harness alone, and a
rung on another is refused at every run (cmem routine): its ladder is
on one harness, said once here (ADR 0148, decision 8). */}}
{{- if eq (toString ($a.lifecycle | default "")) "sessions" }}
{{- $onClaude := list }}{{ $onCodex := list }}
{{- range $name := $names }}{{ if has (toString $name) $codex }}{{ $onCodex = append $onCodex (toString $name) }}{{ else }}{{ $onClaude = append $onClaude (toString $name) }}{{ end }}{{ end }}
{{- if and $onClaude $onCodex }}{{ fail (printf "%s: lifecycle: sessions, and its ladder is on two harnesses (claude: %s; codex: %s): each routine runs as the first turn of a session, whose conversation is on one harness, so every rung is on that one harness (ADR 0148, decision 8)" $who (join ", " ($onClaude | uniq)) (join ", " ($onCodex | uniq))) }}{{ end }}
{{- end }}
{{- range $name := $names }}
{{- if has (toString $name) $codex }}
{{- $life := toString ($a.lifecycle | default "") }}
{{- $starts := list }}
{{- if $a.interactive }}{{ $starts = append $starts "standing" }}
{{- else if eq $life "attended" }}{{ $starts = concat $starts (list "attended" "task-session") }}
{{- else if eq $life "sessions" }}{{ $starts = append $starts "task-session" }}
{{- else }}{{ $starts = append $starts "job" }}{{ end }}
{{- $restricted := and (not $a.interactive) (ne (toString ($a.tools | default "memory")) "all") }}
{{- /* A restricted entry is held by the managed hook to what its tools
name (slice C4), its routines on a rung too (C7). */}}
{{- if $restricted }}{{ $starts = append $starts "restricted" }}{{ if $a.routines }}{{ $starts = append $starts "restricted-routine" }}{{ end }}{{ end }}
{{- /* Under a deny rule (decision 9, slice B5): Codex's managed hook holds
the rules the seam can translate; one it cannot fails the render here. */}}
{{- range $rule := (include "agent.denyRules" (dict "root" $ "agent" $a) | fromJson).all }}
{{- $tool := regexFind "^[^(]+" (toString $rule) }}
{{- if hasPrefix "mcp__" $tool }}
{{- if contains "(" (toString $rule) }}{{ fail (printf "%s: %s is a tier of harness codex, and the deny rule %q holds an MCP tool to its input, which Codex's managed hook cannot (ADR 0148, decision 9)" $who (toString $name) (toString $rule)) }}{{ end }}
{{- else if not (hasKey $seam.permit.rules $tool) }}{{ fail (printf "%s: %s is a tier of harness codex, and the deny rule %q is about a tool the seam cannot translate for Codex (ADR 0148, decision 9): its managed hook holds rules on %s, and on MCP tools by name" $who (toString $name) (toString $rule) (keys $seam.permit.rules | sortAlpha | join ", ")) }}{{ end }}
{{- end }}
{{- if $a.plugins }}{{ $starts = append $starts "plugins" }}{{ end }}
{{- /* The effective mode (decision 9): its own, else auto for a standing
or attended agent, bypass for a job with tools: all, dontAsk for a
restricted job; and what it makes on Codex (internal/harness ModeStart). */}}
{{- $mode := include "agent.effectiveMode" $a }}
{{- $released := eq (toString (index $release (toString $name) | default "")) "bypassPermissions" }}
{{- if and (eq $mode "auto") (not $released) }}{{ $starts = append $starts "auto" }}
{{- else if not (or (eq $mode "bypassPermissions") (eq $mode "auto") (and (eq $mode "dontAsk") $restricted)) }}{{ $starts = append $starts "asks-person" }}{{ end }}
{{- include "harness.refuse" (dict "seam" $seam "starts" $starts "who" (printf "%s: %s" $who (toString $name))) }}
{{- end }}
{{- end }}
{{- end }}
{{- end }}
{{- with .Values.dreamer }}
{{- $ladders := list (.models | default list) }}
{{- range $_, $l := (.modelsFor | default dict) }}{{ $ladders = append $ladders $l }}{{ end }}
{{- $life := eq (toString (.lifecycle | default "")) "sessions" }}
{{- /* The dreamer is a restricted routine (C7): held on Codex by the
managed hook to what it may do (dreamer.restrictedRules). Under
lifecycle: sessions each routine is a session's first turn, whose
conversation is on one harness: every ladder of its is on one, as an
agent's entry's is (ADR 0148, decision 8). */}}
{{- if $life }}
{{- $onClaude := list }}{{ $onCodex := list }}
{{- range $l := $ladders }}{{ range $name := $l }}{{ if has (toString $name) $codex }}{{ $onCodex = append $onCodex (toString $name) }}{{ else }}{{ $onClaude = append $onClaude (toString $name) }}{{ end }}{{ end }}{{ end }}
{{- if and $onClaude $onCodex }}{{ fail (printf "dreamer: lifecycle: sessions, and its ladders (models, modelsFor) are on two harnesses (claude: %s; codex: %s): each routine runs as the first turn of a session, whose conversation is on one harness, so every rung is on that one harness (ADR 0148, decision 8)" (join ", " ($onClaude | uniq)) (join ", " ($onCodex | uniq))) }}{{ end }}
{{- end }}
{{- range $l := $ladders }}{{ range $name := $l }}{{ if has (toString $name) $codex }}
{{- include "harness.refuse" (dict "seam" $seam "starts" (list (ternary "task-session" "job" $life) "restricted" "restricted-routine") "who" (printf "dreamer: %s" (toString $name))) }}
{{- /* The installation's deny rules, which _dreamer.json carries: one the
seam cannot translate fails here, as an entry's does, not each night. */}}
{{- range $rule := (include "agent.denyRules" (dict "root" $ "agent" dict) | fromJson).all }}
{{- $tool := regexFind "^[^(]+" (toString $rule) }}
{{- if hasPrefix "mcp__" $tool }}
{{- if contains "(" (toString $rule) }}{{ fail (printf "dreamer: %s is a tier of harness codex, and the deny rule %q holds an MCP tool to its input, which Codex's managed hook cannot (ADR 0148, decision 9)" (toString $name) (toString $rule)) }}{{ end }}
{{- else if not (hasKey $seam.permit.rules $tool) }}{{ fail (printf "dreamer: %s is a tier of harness codex, and the deny rule %q is about a tool the seam cannot translate for Codex (ADR 0148, decision 9): its managed hook holds rules on %s, and on MCP tools by name" (toString $name) (toString $rule) (keys $seam.permit.rules | sortAlpha | join ", ")) }}{{ end }}
{{- end }}
{{- end }}{{ end }}{{ end }}
{{- end }}
{{- with .Values.dispatcher.queue }}
{{- range $name := list (toString (.model | default "")) (toString (.strongest | default "")) }}{{ if has $name $codex }}
{{- include "harness.refuse" (dict "seam" $seam "starts" (list "task-session" "job") "who" (printf "dispatcher.queue: %s" $name)) }}
{{- end }}{{ end }}
{{- end }}
{{- $strongest := include "tier.strongest" . }}
{{- if has $strongest $codex }}
{{- include "harness.refuse" (dict "seam" $seam "starts" (list "task-session" "job") "who" (printf "the strongest (dispatcher.queue.strongest, else the tier hard): %s" $strongest)) }}
{{- end }}
{{- range $n, $t := $tiers }}{{ if and (has $n $codex) (kindIs "map" $t) (eq (toString $t.model) $strongest) }}
{{- include "harness.refuse" (dict "seam" $seam "starts" (list "task-session" "job") "who" (printf "the strongest (dispatcher.queue.strongest, else the tier hard): %s, the model of %s," $strongest $n)) }}
{{- end }}{{ end }}
{{- if and $strongest $tiers }}
{{- $known := hasKey $tiers $strongest }}
{{- /* One model, as the dispatcher's SameModel has it: what stands in
brackets after a name, and a date of eight digits, left out. */}}
{{- $plain := regexReplaceAll "-[0-9]{8}$" (regexReplaceAll "\\[.*$" $strongest "") "" }}
{{- range $_, $t := $tiers }}{{ if and (kindIs "map" $t) (eq (regexReplaceAll "-[0-9]{8}$" (regexReplaceAll "\\[.*$" (toString $t.model) "") "") $plain) }}{{ $known = true }}{{ end }}{{ end }}
{{- if not $known }}{{ fail (printf "dispatcher.queue.strongest: %q is no tier and no tier's model; an item or a child is hard when it names the strongest tier's model (ADR 0148, decision 1)" $strongest) }}{{ end }}
{{- end }}
{{- if not $strongest }}
{{- range $a := (.Values.agents | default list) }}{{ if and (kindIs "map" $a) (or $a.hardChildren $a.addsHardItems) }}
{{- fail (printf "agent %s: hardChildren and addsHardItems bound the strongest model's work, and the installation names no strongest (dispatcher.queue.strongest, or a tier hard; ADR 0148, decision 1)" (toString $a.name)) }}
{{- end }}{{ end }}
{{- end }}
{{- end -}}

{{- /* An entry's effective mode (ADR 0148, decision 9; internal/harness
Effective): its own, else auto for a standing or attended agent, dontAsk
for a restricted job (whose own mode the chart refuses), bypass for a job
with tools: all. The render's check and the pod's AGENT_EFFECTIVE_MODE
are this one reckoning. */ -}}
{{- define "agent.effectiveMode" -}}
{{- if or .interactive (eq (toString (.lifecycle | default "")) "attended") }}{{ toString (.permissionMode | default "auto") }}
{{- else if include "agent.restricted" . }}dontAsk
{{- else }}{{ toString (.permissionMode | default "bypassPermissions") }}{{ end }}
{{- end -}}

{{- /* "1" for a restricted entry (ADR 0061): a job, not standing or
attended, whose tools are not all; its harness holds it to the commands
it names, so its pods have no free shell. The effective mode and Codex's
hold read this one test. */ -}}
{{- define "agent.restricted" -}}
{{- if and (not .interactive) (ne (toString (.lifecycle | default "")) "attended") (ne (toString (.tools | default "memory")) "all") }}1{{ end }}
{{- end -}}

{{- /* Whether an entry's pods refuse every session of Codex's (ADR 0148,
decision 9, slice B1), given the root and the entry: "1" where its pods
have a free shell (it is not restricted) and either a deny rule holds it
(agent.deniedTools, or a deny in agent.permissions or its own
permissions), which Codex does not keep, or its effective mode is not
bypass and it releases no tier to bypass (permissionModeFor). There Codex,
which runs only in bypass here, may not run at all:
/etc/codex/requirements.toml, root's, says allow_local = false, which
Codex reads above every home and command line. A deny rule no longer
refuses it (slice B5): the managed hook holds it (agent.codexRequirements,
agent.denyRules). */ -}}
{{- define "agent.codexRefused" -}}
{{- $a := .agent }}
{{- $held := ne (include "agent.effectiveMode" $a) "bypassPermissions" }}
{{- if and (not (include "agent.restricted" $a)) $held (empty ($a.permissionModeFor | default dict)) }}1{{ end }}
{{- end -}}

{{- /* An entry's deny rules as Codex's managed hook reads them (ADR 0148,
decision 9, slice B5), given the root and the entry: JSON with deniedTools
(agent.deniedTools), deny (agent.permissions' deny and the entry's own:
the rules the first harness is given as AGENT_DENIED_TOOLS and
AGENT_PERMISSIONS) and all, both together, for the chart's own reading.
Laid as /etc/codex/permit.json in every agent's pod, root's, on no volume
of the session. */ -}}
{{- define "agent.denyRules" -}}
{{- $tools := .root.Values.agent.deniedTools | default list }}
{{- $deny := list }}
{{- range $p := list .root.Values.agent.permissions (get (.agent | default dict) "permissions") }}
{{- if kindIs "map" $p }}{{ $deny = concat $deny (get $p "deny" | default list) }}{{ end }}
{{- end }}
{{- dict "deniedTools" $tools "deny" (uniq $deny) "all" (concat $tools (uniq $deny)) | toJson }}
{{- end -}}

{{- /* Which of Codex's requirements an entry's pods are given over the
image's (the key of agent-codex-requirements), given the root and the
entry: _refused.toml where Codex starts no session (agent.codexRefused);
NAME.toml for an entry under a deny rule or held to what its tools name
(agent.codexHeld); nothing where the image's own stand, and nothing of
an entry's for the platform's own templates (dispatched.yaml: a
cronjob), which are no entry, start no Codex and whose names are not
the ConfigMap's keys. */ -}}
{{- define "agent.codexRequirements" -}}
{{- if include "agent.codexRefused" . }}_refused.toml
{{- else if hasKey .agent "cronjob" }}
{{- else if or (include "agent.denyRules" . | fromJson).all (include "agent.restricted" .agent) }}{{ .agent.name }}.toml
{{- end }}
{{- end -}}

{{- /* A restricted entry's allowance as Codex's managed hook reads it (ADR
0148, decision 9, slice C4; internal/harness PermitRestricted), given the
root and the entry: JSON of what its tools name, as cmem routine reads
them for the first harness (agent.namedTools, or tools: memory with the
dispatcher's client where the pod can message), and the installation's
skills (laid out at /tmp/agent-skills from /etc/agent/skills: the
first harness reads them as the Skill tool's files). Nothing for an entry
that is not restricted. */ -}}
{{- define "agent.restrictedRules" -}}
{{- $a := .agent }}
{{- if include "agent.restricted" $a }}
{{- $skills := list "/etc/agent/skills" "/tmp/agent-skills" }}
{{- if kindIs "map" $a.tools }}{{ $t := $a.tools }}
{{- $mcp := list }}
{{- range $server, $names := ($t.mcp | default dict) }}{{ range $names }}{{ $mcp = append $mcp (printf "mcp__%s__%s" $server .) }}{{ end }}{{ end }}
{{- $read := $t.read | default list }}
{{- if $a.definition }}{{ $read = append $read "/etc/agent/installation" | uniq }}{{ end }}
{{- dict "memory" (default false $t.memory) "messages" false "run" ($t.run | default list) "commands" ($t.commands | default list) "mcp" $mcp "read" (concat $read $skills) "write" list | toJson }}
{{- else }}
{{- dict "memory" true "messages" (not (not .root.Values.dispatcher.enabled)) "run" list "commands" list "mcp" list "read" $skills "write" list | toJson }}
{{- end }}
{{- end }}
{{- end -}}

{{- /* "1" where a ladder (dict "root" $ "names" LIST) has a rung on a tier
of harness codex: give the pod its ladder as written then
(CMEM_ROUTINE_LADDER). */ -}}
{{- define "tier.codexRung" -}}
{{- $tiers := include "tiers.entries" .root | fromJson }}{{ $on := false }}
{{- range .names }}{{ with index $tiers (toString .) }}{{ if eq (toString (.harness | default "")) "codex" }}{{ $on = true }}{{ end }}{{ end }}{{ end }}
{{- if $on }}1{{ end }}
{{- end -}}

{{- /* The dreamer's allowance as Codex's managed hook reads it (ADR 0148,
slice C7; internal/harness PermitRestricted), given the root: what cmem
routine gives its first harness from the dreamer's pod (dreamer.yaml):
the memory's commands, messages where it is a party to them, the
commands that only read (dreamer.commands), its MCP tools
(dreamer.mcpTools), the definitions where it reads them
(dreamer.definitions), and the installation's skills, as for a
restricted entry (agent.restrictedRules). Laid as _dreamer.json of
agent-codex-permit. */ -}}
{{- define "dreamer.restrictedRules" -}}
{{- $d := .Values.dreamer }}
{{- $mcp := list }}
{{- range $server, $names := ($d.mcpTools | default dict) }}{{ range $names }}{{ $mcp = append $mcp (printf "mcp__%s__%s" $server .) }}{{ end }}{{ end }}
{{- $read := list }}
{{- if $d.definitions }}{{ $read = list "/etc/agent/definitions" "/etc/agent/installation" }}{{ end }}
{{- $messages := and .Values.dispatcher.enabled (ne $d.messages false) }}
{{- dict "memory" true "messages" (not (not $messages)) "run" list "commands" ($d.commands | default list) "mcp" $mcp "read" (concat $read (list "/etc/agent/skills" "/tmp/agent-skills")) "write" list | toJson }}
{{- end -}}

{{- /* Codex's requirements for an entry with a free shell under a deny rule
(ADR 0148, decision 9, slice B5), given the root and the entry. The
managed hook holds the rules on each call of a tool; these switch off what
passes no hook: the shell that is typed into (features.unified_exec), and
Codex's hosted search where a rule denies fetching or searching. And a
second layer under the hook, Codex's own command rules: each deny of a
command by its first words (Bash(git push *), Bash(git push:*)) is a
forbidden prefix there, which Codex holds on a line's commands by its own
parser, approvals bypassed or not. */ -}}
{{- define "agent.codexHeld" -}}
{{- $rules := (include "agent.denyRules" . | fromJson).all }}
{{- $restricted := include "agent.restricted" .agent }}
{{- /* A restricted entry fetches nothing (slice C4). */ -}}
{{- $web := not (not $restricted) }}{{ $forbidden := list }}
{{- range $rules }}
{{- if has (regexFind "^[^(]+" (toString .)) (list "WebFetch" "WebSearch") }}{{ $web = true }}{{ end }}
{{- if regexMatch "^Bash\\([A-Za-z0-9_./=-]+( [A-Za-z0-9_./=-]+)*( \\*|:\\*)\\)$" (toString .) }}
{{- $tokens := list }}
{{- range (regexReplaceAll "^Bash\\((.*?)( \\*|:\\*)\\)$" (toString .) "${1}" | splitList " ") }}{{ $tokens = append $tokens (printf "{ token = %s }" (toJson .)) }}{{ end }}
{{- $forbidden = append $forbidden (printf "  { pattern = [%s], decision = \"forbidden\", justification = %s }," (join ", " $tokens) (toJson (printf "the installation's rule %s denies it" (toString .)))) }}
{{- end }}
{{- end -}}
{{- if $restricted }}
# Laid by the chart (ADR 0148, decision 9, slice C4): this entry is held
# to what its tools name, which the managed hook holds on each call of a
# tool, as it holds any deny rule of it. What is
{{- else }}
# Laid by the chart (ADR 0148, decision 9, slice B5): this entry is under a
# deny rule, which the managed hook holds on each call of a tool. What is
{{- end }}
# typed into a command already running passes no hook, so the shell that
# takes it is off: each command is a call. And only the managed hooks run:
# Codex takes a hook's rewriting of a call with no second look by the
# others, so a hook of a home or a project could change a call after the
# managed one let it through.
allow_managed_hooks_only = true
{{- if $web }}
# A rule denies fetching or searching, or the entry is restricted: Codex's
# hosted search, which runs at the provider and passes no hook, is off.
allowed_web_search_modes = ["disabled"]
{{- end }}

[features]
hooks = true
unified_exec = false
{{- if $forbidden }}

# The denied commands again, as Codex's own command rules.
[rules]
prefix_rules = [
{{ join "\n" $forbidden }}
]
{{- end }}
{{- end -}}

{{- /* The refusal of a start (dict "seam" SEAM "starts" LIST "who"
WORDS): the first row of the seam's list, in its order, of harness codex
and one of the starts. */ -}}
{{- define "harness.refuse" -}}
{{- range .seam.notBuilt }}
{{- if and (eq .harness "codex") (has .start $.starts) (not (has .start ($.seam.trying | default list))) }}{{ fail (printf "%s is a tier of harness codex: harness codex: %s (until slice %s of ADR 0148)" $.who .reason .until) }}{{ end }}
{{- end }}
{{- end -}}

{{- /* The strongest (ADR 0148, decision 1): dispatcher.queue.strongest,
else the tier hard where there is one, else nothing. A tier's name or a
model's. */ -}}
{{- define "tier.strongest" -}}
{{- $q := .Values.dispatcher.queue | default dict }}
{{- if $q.strongest }}{{ $q.strongest }}{{ else if hasKey (include "tiers.entries" . | fromJson) "hard" }}hard{{ end }}
{{- end -}}

{{- /* A name given where a model is named (dict "root" $ "name" NAME): the
model of the tier of that name, or the name as it is. */ -}}
{{- define "tier.model" -}}
{{- $t := index (include "tiers.entries" .root | fromJson) (toString .name) }}
{{- if $t }}{{ $t.model }}
{{- else if has (toString .name) (list "check" "scoped" "work" "hard") }}
{{- fail (printf "tiers.%s is missing: restore the tier or replace it in the model defaults" .name) }}
{{- else }}{{ .name }}{{ end }}
{{- end -}}

{{- /* Model settings used only by Claude, including the hourly probe.
A Codex tier has a separate plan reading, with no model (ADR 0148). */ -}}
{{- define "tier.claudeModel" -}}
{{- if include "tier.codexRung" (dict "root" .root "names" (list .name)) }}
{{- fail (printf "%s cannot use Codex tier %s" .where .name) }}
{{- end }}
{{- include "tier.model" . }}
{{- end -}}

{{- /* A ladder (dict "root" $ "names" LIST), each name resolved, joined
with commas. */ -}}
{{- define "tier.models" -}}
{{- $out := list }}
{{- range .names }}{{ $out = append $out (include "tier.model" (dict "root" $.root "name" .)) }}{{ end }}
{{- join "," $out }}
{{- end -}}

{{- /* The tier a name is (dict "root" $ "name" NAME): the name where it is
a tier's, else nothing. */ -}}
{{- define "tier.name" -}}
{{- if hasKey (include "tiers.entries" .root | fromJson) (toString .name) }}{{ .name }}{{ end }}
{{- end -}}

{{- /* The effort of the tier a name is (dict "root" $ "name" NAME), or
nothing. */ -}}
{{- define "tier.effort" -}}
{{- with index (include "tiers.entries" .root | fromJson) (toString .name) }}{{ .effort | default "" }}{{ end }}
{{- end -}}

{{- /* The tier env of a pod (dict "root" $ "first" NAME): the tier its
entry asked for (the first model it names, where that is a tier's
name), and the installation's tiers, for a run's record of the tier that
answered. */ -}}
{{- define "tier.env" -}}
{{- with (include "tier.name" (dict "root" .root "name" .first)) }}
- name: AGENT_TIER
  value: {{ . | quote }}
{{- end }}
{{- with (include "tiers.json" .root) }}
- name: AGENT_TIERS
  value: {{ . | quote }}
{{- end }}
{{- end -}}

{{- /* A pod's own account, which is nothing to the cluster's API. */ -}}
{{- define "pod.account" -}}
apiVersion: v1
kind: ServiceAccount
metadata:
  name: {{ .name }}
  namespace: {{ .root.Release.Namespace }}
  {{- with .annotations }}
  annotations:
    {{- toYaml . | nindent 4 }}
  {{- end }}
automountServiceAccountToken: false
{{- end -}}

{{- /* Whom a pod may ask for names: the cluster's name service, and the
addresses a node-local cache answers on. */ -}}
{{- define "dns.peers" -}}
- namespaceSelector:
    matchLabels:
      kubernetes.io/metadata.name: kube-system
  podSelector:
    matchLabels:
      k8s-app: kube-dns
{{- range .Values.egress.nameServers }}
- ipBlock: {cidr: {{ . }}/32}
{{- end }}
{{- end -}}

{{- /* The words of an agent's entry, and of the dreamer's. A word the chart
does not know would be left out without a sound, and whoever wrote it
would go on thinking it said something: the render fails instead, and
names every such word with the entry it is in. So does a word the chart
knows on the kind of entry where it says nothing: a job's own words (its
routines, its schedule, what it may do) on an interactive agent, and an
interactive agent's own (its home, the model its sessions start on) on a
job. */ -}}
{{- define "entries.known" -}}
{{- $both := list "name" "interactive" "models" "proxyLimit" "writtenBy" "scope" "memoryRole" "mcp" "plugins" "env" "google" "resources" "hostPaths" "groups" "share" "definition" "effort" "autoCompactWindow" "addsItems" "addsHardItems" "addsBudget" "lifecycle" "permissionMode" "permissionModeFor" "account" "toolCache" "permissions" }}
{{- $job := list "routines" "command" "schedule" "suspend" "dispatched" "takesMessages" "priority" "after" "afterWithin" "catchUpSeconds" "deadlineSeconds" "waitForLimitMinutes" "budgetUSD" "tools" "hardChildren" "maxLive" "taskBudget" "workFrom" "sharedWork" }}
{{- $standing := list "storage" "model" }}
{{- $words := concat $both $job $standing }}
{{- $dreamer := list "routines" "schedule" "suspend" "dispatched" "priority" "after" "afterWithin" "catchUpSeconds" "deadlineSeconds" "models" "modelsFor" "budgetUSD" "proxyLimit" "resources" "mcp" "mcpTools" "commands" "definitions" "messages" "writtenBy" "effort" "autoCompactWindow" "lifecycle" "taskBudget" "questions" }}
{{- $bad := list }}
{{- range $i, $a := .Values.agents }}
{{- if not (kindIs "map" $a) }}{{ fail (printf "agents: entry %d is not an agent's entry (a name and what it is to do)" (add $i 1)) }}{{ end }}
{{- $who := printf "agent %s" ($a.name | default (printf "(entry %d, which has no name)" (add $i 1)) | toString) }}
{{- if eq (toString $a.name) "dreamer" }}{{ fail "agents: an agent may not be named dreamer: that is the dreamer's own name at the dispatcher and in the cluster" }}{{ end }}
{{- if eq (toString $a.name) "dispatcher" }}{{ fail "agents: an agent may not be named dispatcher: that is the dispatcher's own name as a sender of messages" }}{{ end }}
{{- $stray := list }}{{- $jobs := list }}{{- $standings := list }}
{{- range $word, $_ := $a }}
{{- if not (has $word $words) }}{{ $stray = append $stray $word }}
{{- else if and $a.interactive (has $word $job) }}{{ $jobs = append $jobs $word }}
{{- else if and (not $a.interactive) (has $word $standing) }}{{ $standings = append $standings $word }}
{{- end }}
{{- end }}
{{- with $stray }}{{ $bad = append $bad (printf "%s: %s" $who (join ", " (sortAlpha .))) }}{{ end }}
{{- with $jobs }}{{ $bad = append $bad (printf "%s: %s (a job's words, which say nothing on an interactive agent)" $who (join ", " (sortAlpha .))) }}{{ end }}
{{- with $standings }}{{ $bad = append $bad (printf "%s: %s (an interactive agent's words, which say nothing on a job%s)" $who (join ", " (sortAlpha .)) (ternary "; a job's ladder is models: [...]" "" (has "model" .))) }}{{ end }}
{{- end }}
{{- $stray := list }}
{{- range $word, $_ := .Values.dreamer }}{{- if not (has $word $dreamer) }}{{ $stray = append $stray $word }}{{- end }}{{- end }}
{{- with $stray }}{{ $bad = append $bad (printf "dreamer: %s" (join ", " (sortAlpha .))) }}{{ end }}
{{- with $bad }}
{{- fail (printf "the values say words the chart does not know, or knows only of another kind of entry, which would be left out without a sound: %s. An agent's entry has: %s; a job also: %s; an interactive agent also: %s. The dreamer has: %s." (join "; " .) (join ", " (sortAlpha $both)) (join ", " (sortAlpha $job)) (join ", " (sortAlpha $standing)) (join ", " (sortAlpha $dreamer))) }}
{{- end }}
{{- end -}}

{{- /* The schedules the dispatcher keeps, as JSON: those listed under
dispatcher.schedules, each agent with dispatched: true, and the usage
reading. An agent's run may start up to its catch-up late before it counts
as not started, and is given ten minutes beyond its Job's own deadline, so
that the Job's failure, not an overrun, is what is told. */ -}}
{{- /* A schedule s with the after and afterWithin of the values v, when
set (ADR 0062). */ -}}
{{- define "dispatcher.after" -}}
{{- $s := index . 0 }}{{- $v := index . 1 }}
{{- if $v.after }}{{- $_ := set $s "after" $v.after }}{{ end }}
{{- if $v.afterWithin }}{{- $_ := set $s "afterWithin" $v.afterWithin }}{{ end }}
{{- toJson $s }}
{{- end -}}

{{- /* A tick of an agent under the session lifecycle runs its routines as
lifecycle tasks, each with taskBudget weighted tokens (none:
sessions.messageBudget), in place of a Job (ADR 0103). */ -}}
{{- define "dispatcher.lifecycleTick" -}}
{{- $s := index . 0 }}{{- $v := index . 1 }}{{- $name := index . 2 }}
{{- if $v.lifecycle }}
{{- $_ := set $s "lifecycle" $name }}
{{- $_ := set $s "routines" $v.routines }}
{{- with $v.taskBudget }}
{{- if not (and (or (kindIs "int" .) (kindIs "int64" .) (and (kindIs "float64" .) (eq (float64 (int64 .)) .))) (ge (int64 .) 1)) }}{{ fail (printf "%s: taskBudget is each scheduled routine's budget in weighted tokens, a whole number from 1; leave it out for sessions.messageBudget" $name) }}{{ end }}
{{- $_ := set $s "budget" (int64 .) }}
{{- end }}
{{- end }}
{{- toJson $s }}
{{- end -}}

{{- /* The agents whose work is tasks with sessions apart from pods (ADR
0099), as a JSON list of names: those whose entry says lifecycle:
sessions, and the dreamer when its section does. */ -}}
{{- define "lifecycle.agents" -}}
{{- $out := list }}
{{- range .Values.agents }}{{ if hasKey . "lifecycle" }}{{ $out = append $out .name }}{{ end }}{{ end }}
{{- with .Values.dreamer.lifecycle }}
{{- if ne (toString .) "sessions" }}{{ fail "dreamer: lifecycle is sessions (its routines run as sessions' tasks), or left out" }}{{ end }}
{{- $out = append $out "dreamer" }}
{{- end }}
{{- toJson $out }}
{{- end -}}

{{- define "dispatcher.schedules" -}}
{{- $out := list }}
{{- range .Values.dispatcher.schedules }}{{ $out = append $out . }}{{ end }}
{{- range .Values.agents }}
{{- if and .dispatched (not .interactive) }}
{{- $s := dict "name" (printf "agent-%s" .name) "class" (printf "agent-%s" .name) "cron" .schedule "timeZone" "UTC" "startWithin" (printf "%ds" (int (.catchUpSeconds | default 86400))) "timeout" (printf "%ds" (add (int (.deadlineSeconds | default 3600)) 600)) "priority" (int (.priority | default 0)) }}
{{- $s = include "dispatcher.after" (list $s .) | fromJson }}
{{- $out = append $out (include "dispatcher.lifecycleTick" (list $s . .name) | fromJson) }}
{{- end }}
{{- end }}
{{- /* The installation's own nightly and twice-daily jobs, each when its
value says (ADR 0059); the dreamer only while it is switched on. */ -}}
{{- with .Values.dreamer }}
{{- if and .dispatched (not .suspend) }}
{{- $s := dict "name" "dreamer" "class" "dreamer" "cron" .schedule "timeZone" "UTC" "startWithin" (printf "%ds" (int .catchUpSeconds)) "timeout" (printf "%ds" (add (int .deadlineSeconds) 600)) "priority" (int .priority) }}
{{- $s = include "dispatcher.after" (list $s .) | fromJson }}
{{- $out = append $out (include "dispatcher.lifecycleTick" (list $s . "dreamer") | fromJson) }}
{{- end }}
{{- end }}
{{- with .Values.backup }}
{{- if and .enabled .dispatched }}
{{- $s := dict "name" "backup" "class" "backup" "cron" .schedule "timeZone" "UTC" "startWithin" (printf "%ds" (int .catchUpSeconds)) "timeout" (printf "%ds" (add (int .deadlineSeconds) 600)) "priority" (int .priority) }}
{{- $out = append $out (include "dispatcher.after" (list $s .) | fromJson) }}
{{- end }}
{{- end }}
{{- with .Values.agent.warm }}
{{- if and .enabled .dispatched }}
{{- $s := dict "name" "agent-warm" "class" "agent-warm" "cron" .schedule "timeZone" "UTC" "startWithin" (printf "%ds" (int .catchUpSeconds)) "timeout" (printf "%ds" (add (int .deadlineSeconds) 600)) "priority" (int .priority) }}
{{- $out = append $out (include "dispatcher.after" (list $s .) | fromJson) }}
{{- end }}
{{- end }}
{{- /* The tool cache's job (ADR 0123), hourly unless said. */ -}}
{{- with .Values.toolCache }}
{{- if and .tools .dispatched }}
{{- $out = append $out (dict "name" "tool-cache" "class" "tool-cache" "cron" .schedule "timeZone" "UTC" "startWithin" (printf "%ds" (int .catchUpSeconds)) "timeout" (printf "%ds" (add (int .deadlineSeconds) 600)) "priority" (int .priority)) }}
{{- end }}
{{- end }}
{{- /* A watch asks its source on its own schedule (ADR 0063). */ -}}
{{- range .Values.dispatcher.watches }}
{{- $out = append $out (dict "name" (printf "watch-%s" .name) "class" (printf "watch-%s" .name) "cron" (required "a watch needs a cron" .cron) "timeZone" (.timeZone | default "UTC") "startWithin" "10m" "timeout" (printf "%ds" (max 900 (add (int (include "watch.seconds" .)) 300))) "priority" (int (.priority | default 60))) }}
{{- end }}
{{- if .Values.usage.enabled }}
{{- with .Values.usage }}
{{- $out = append $out (dict "name" "usage" "class" "agent-usage" "cron" .schedule "timeZone" "UTC" "startWithin" "30m" "timeout" (printf "%ds" (add (int .deadlineSeconds) 600)) "priority" (int .priority)) }}
{{- end }}
{{- end }}
{{- toJson $out }}
{{- end -}}

{{- /* The models the usage reading reads (ADR 0043), as MODEL=HOURS,...:
every model the installation's definitions name (each agent's ladder, or
its default; a standing agent's model where the values give one; the
dreamer's ladders) and the reading's own, with usage.addModels and less
usage.skipModels. The reading's own model is read every hour, the others
every usage.everyHours, unless usage.everyHoursFor says otherwise. */ -}}
{{- define "usage.models" -}}
{{- $u := .Values.usage }}
{{- $probe := include "tier.claudeModel" (dict "root" $ "name" $u.model "where" "usage.model") }}
{{- $ms := list $u.model }}
{{- range .Values.agents }}
{{- if .interactive }}
{{- with .model }}{{ $ms = append $ms . }}{{ end }}
{{- range .models }}{{ $ms = append $ms . }}{{ end }}
{{- else }}
{{- range (.models | default (list "scoped")) }}{{ $ms = append $ms . }}{{ end }}
{{- end }}
{{- end }}
{{- range .Values.dreamer.models }}{{ $ms = append $ms . }}{{ end }}
{{- range $routine, $ladder := .Values.dreamer.modelsFor }}{{ range $ladder }}{{ $ms = append $ms . }}{{ end }}{{ end }}
{{- range $u.addModels }}{{ $ms = append $ms . }}{{ end }}
{{- $resolved := list }}
{{- range $ms }}
{{- /* Codex has a separate plan reading, with no model (ADR 0148). */}}
{{- if not (include "tier.codexRung" (dict "root" $ "names" (list .))) }}
{{- $resolved = append $resolved (include "tier.model" (dict "root" $ "name" .)) }}
{{- end }}
{{- end }}
{{- $out := list }}
{{- range uniq $resolved }}
{{- if not (has . $u.skipModels) }}
{{- $every := ternary 1 $u.everyHours (eq . $probe) }}
{{- with index ($u.everyHoursFor | default dict) . }}{{ $every = . }}{{ end }}
{{- $out = append $out (printf "%s=%d" . (int $every)) }}
{{- end }}
{{- end }}
{{- join "," $out }}
{{- end -}}

{{- /* Who may write to each agent and its sessions besides the owner, its
own sessions and an answer (ADR 0047), as JSON: each agent's writtenBy.
A name there that is not an agent of the installation fails the render. */ -}}
{{- define "dispatcher.writers" -}}
{{- $names := list }}
{{- range .Values.agents }}{{ $names = append $names .name }}{{ end }}
{{- $out := dict }}
{{- range .Values.agents }}
{{- $agent := .name }}
{{- range (.writtenBy | default list) }}
{{- /* The dreamer may be named where it sends messages (ADR 0107). */}}
{{- if eq . "dreamer" }}
{{- if not $.Values.dreamer.messages }}
{{- fail (printf "agents: %s: writtenBy names the dreamer, which sends no messages here (dreamer.messages is off)" $agent) }}
{{- end }}
{{- else if and $.Values.dispatcher.improvement.surveyor (eq . $.Values.dispatcher.improvement.surveyor) }}
{{- fail (printf "agents: %s: writtenBy names %s, the surveyor of the improvement list, which reads what every session wrote and so reaches another agent only by a brief the dispatcher lets through (ADR 0058)" $agent .) }}
{{- else if not (has . $names) }}
{{- fail (printf "agents: %s: writtenBy names %q, which is not an agent here (the agents are %s)" $agent . (join ", " $names)) }}
{{- end }}
{{- end }}
{{- with .writtenBy }}{{ $_ := set $out $agent . }}{{ end }}
{{- end }}
{{- /* The dreamer may be written to by the agents its own list names (ADR
0083), under the checks of an
agent's list; only where it is a party to messages. */}}
{{- with .Values.dreamer.writtenBy }}
{{- if not $.Values.dreamer.messages }}{{ fail "dreamer.writtenBy: the dreamer takes no messages here (dreamer.messages is off)" }}{{ end }}
{{- range . }}
{{- if eq . "dreamer" }}{{ fail "dreamer.writtenBy names the dreamer itself; its own sessions may write to it already" }}{{ end }}
{{- if and $.Values.dispatcher.improvement.surveyor (eq . $.Values.dispatcher.improvement.surveyor) }}
{{- fail (printf "dreamer.writtenBy names %s, the surveyor of the improvement list, which reads what every session wrote and so reaches another agent only by a brief the dispatcher lets through (ADR 0058)" .) }}
{{- end }}
{{- if not (has . $names) }}
{{- fail (printf "dreamer.writtenBy names %q, which is not an agent here (the agents are %s)" . (join ", " $names)) }}
{{- end }}
{{- end }}
{{- $_ := set $out "dreamer" . }}
{{- end }}
{{- with .Values.dispatcher.host }}
{{- if has .place $names }}
{{- fail (printf "dispatcher.host.place: %q is the name of an agent here; the owner's machine needs a name of its own" .place) }}
{{- end }}
{{- range (.writtenBy | default list) }}
{{- if not (has . $names) }}
{{- fail (printf "dispatcher.host.writtenBy names %q, which is not an agent here (the agents are %s)" . (join ", " $names)) }}
{{- end }}
{{- end }}
{{- if and .place .writtenBy }}{{ $_ := set $out .place .writtenBy }}{{ end }}
{{- end }}
{{- toJson $out }}
{{- end -}}

{{- /* The improvement loop's settings (ADR 0058), as JSON. The surveyor and
the agents of the list are agents of the installation. */ -}}
{{- define "dispatcher.improvement" -}}
{{- $names := list }}
{{- range .Values.agents }}{{ $names = append $names .name }}{{ end }}
{{- with .Values.dispatcher.improvement }}
{{- range (.agents | default list) }}
{{- if not (has . $names) }}
{{- fail (printf "dispatcher.improvement.agents names %q, which is not an agent here (the agents are %s)" . (join ", " $names)) }}
{{- end }}
{{- end }}
{{- if and .surveyor (not (has .surveyor $names)) }}
{{- fail (printf "dispatcher.improvement.surveyor is %q, which is not an agent here (the agents are %s)" .surveyor (join ", " $names)) }}
{{- end }}
{{- if and (eq (.usage.rule | default "below") "room") (not $.Values.dispatcher.pace.room) }}
{{- fail "dispatcher.improvement.usage.rule: room needs dispatcher.pace.room, which records the room pacing expects (ADR 0060)" }}
{{- end }}
{{- if and (or .send .notify) (not .surveyor) }}
{{- fail "dispatcher.improvement: send and notify need a surveyor" }}
{{- end }}
{{- toJson . }}
{{- end }}
{{- end }}

{{- /* The names of the watches (ADR 0063), with commas. An agent may not be
named as a watch's job is: the dispatcher knows a watch's job by that name. */ -}}
{{- /* A watch's timeout in seconds: its look's bound (2m unless said),
in whole hours, minutes and seconds (8m, 1m30s), at most 20m. Its Job
and its task are given that and room to start and tell the dispatcher, so
a large page on a slow way out is held by the timeout the watch names. */ -}}
{{- define "watch.seconds" -}}
{{- $t := toString (.timeout | default "2m") }}
{{- if not (regexMatch "^([0-9]+h)?([0-9]+m)?([0-9]+s)?$" $t) }}{{ fail (printf "dispatcher.watches: %s: timeout %q is whole hours, minutes and seconds, as 8m or 1m30s" .name $t) }}{{ end }}
{{- $s := 0 }}
{{- range (regexFindAll "[0-9]+[hms]" $t -1) }}
{{- $n := int (regexFind "[0-9]+" .) }}
{{- if hasSuffix "h" . }}{{ $s = add $s (mul $n 3600) }}{{ else if hasSuffix "m" . }}{{ $s = add $s (mul $n 60) }}{{ else }}{{ $s = add $s $n }}{{ end }}
{{- end }}
{{- if or (lt (int $s) 1) (gt (int $s) 1200) }}{{ fail (printf "dispatcher.watches: %s: timeout %q is above 0 and at most 20m" .name $t) }}{{ end }}
{{- $s }}
{{- end -}}

{{- define "dispatcher.watches" -}}
{{- range .Values.agents }}
{{- if hasPrefix "watch-" .name }}{{ fail (printf "agents: %s: a name that starts with watch- is a watch's job's (dispatcher.watches)" .name) }}{{ end }}
{{- end }}
{{- $names := list }}
{{- range .Values.dispatcher.watches }}
{{- if not (regexMatch "^[a-z0-9][a-z0-9-]{0,30}$" .name) }}{{ fail (printf "dispatcher.watches: %q: a watch's name is lowercase letters, digits and -" .name) }}{{ end }}
{{- if eq (empty .url) (empty .command) }}{{ fail (printf "dispatcher.watches: %s has a url or a command, one of them" .name) }}{{ end }}
{{- $names = append $names .name }}
{{- end }}
{{- join "," $names }}
{{- end -}}

{{- /* The peers a service reached from outside the namespace admits
(SERVICE.service.admitFrom): each a CIDR, as the pod sees the caller, or
pods of another namespace by their labels ({namespace, podLabels}), which
is what a cluster's own load balancer is where it runs as pods. */ -}}
{{- define "admit.peers" -}}
{{- range . }}
{{- if kindIs "string" . }}
- ipBlock: {cidr: {{ . | quote }}}
{{- else }}
- namespaceSelector:
    matchLabels:
      kubernetes.io/metadata.name: {{ required "an admitFrom entry that is not a CIDR names a namespace" .namespace | quote }}
  podSelector:
    matchLabels:
      {{- toYaml (required "an admitFrom entry that names a namespace names the pods' labels" .podLabels) | nindent 6 }}
{{- end }}
{{- end }}
{{- end -}}

{{- /* The node directory that holds the shared folders (ADR 0098),
where this agent has one: agent.share.nodePath, unless the installation
names none or the agent's entry says share: false. Given the root and the
agent. Its own folder is NAME under it. */ -}}
{{- define "agent.shareNodePath" -}}
{{- $path := .root.Values.agent.share.nodePath | default "" | trimSuffix "/" }}
{{- if and $path (ne (toString .agent.share) "false") }}
{{- if not (hasPrefix "/" $path) }}{{ fail (printf "agent.share.nodePath %q is not an absolute path" $path) }}{{ end }}
{{- if not (regexMatch "^[a-z0-9]([-a-z0-9]*[a-z0-9])?$" (toString .agent.name)) }}{{ fail (printf "agent %s: a shared folder is named for its agent, and this name is not a plain one" (toString .agent.name)) }}{{ end }}
{{- $path }}
{{- end }}
{{- end -}}

{{- /*
The agent the dreamer's questions go to before the owner (ADR
0121), checked: an agent of the installation whose work is
tasks (lifecycle: sessions), held to named tools that only read and
reply (ADR 0061: its brief quotes memory any agent wrote), whose writtenBy names the dreamer, with the
dreamer's routines run as sessions and the dispatcher on; perDay, budget
and withinMinutes whole numbers from 1. Empty where none is named.
*/ -}}
{{- define "dreamer.answerer" -}}
{{- $q := .Values.dreamer.questions | default dict }}
{{- range $k, $_ := $q }}
{{- if not (has $k (list "answerer" "perDay" "budget" "withinMinutes")) }}{{ fail (printf "dreamer.questions.%s is not one of answerer, perDay, budget, withinMinutes" $k) }}{{ end }}
{{- end }}
{{- with $q.answerer }}
{{- $name := toString . }}
{{- $entry := dict }}
{{- range $.Values.agents }}{{ if eq .name $name }}{{ $entry = . }}{{ end }}{{ end }}
{{- if not $entry }}{{ fail (printf "dreamer.questions.answerer: %q is not an agent here" $name) }}{{ end }}
{{- if ne (toString ($entry.lifecycle | default "")) "sessions" }}{{ fail (printf "dreamer.questions.answerer: agent %s's work is not tasks (lifecycle: sessions): the questions become a task of the agent it names, which an attended agent takes from nobody but the owner and a standing one keeps until a session of its takes it" $name) }}{{ end }}
{{- if not (kindIs "map" $entry.tools) }}{{ fail (printf "dreamer.questions.answerer: agent %s's tools are not named (ADR 0061): its task quotes memory entries any agent wrote, some from text read outside, so it is held to what answering needs (for example run: [dispatcher reply, dispatcher task finish, cmem recall, cmem get], with definition: true to read the definition)" $name) }}{{ end }}
{{- /* What the map allows, not only that it is one: reading (read,
commands that only read), the memory's reads and the dispatcher's reply
and finish. No memory writes, no MCP tools (which the chart cannot tell
from writes), no other command: a planted entry asks for those. */ -}}
{{- if $entry.tools.memory }}{{ fail (printf "dreamer.questions.answerer: agent %s's tools.memory gives it the whole memory command, cmem note included; name the reads instead (run: [cmem recall, cmem get])" $name) }}{{ end }}
{{- if $entry.tools.mcp }}{{ fail (printf "dreamer.questions.answerer: agent %s's tools.mcp names MCP tools, which may write; the answering agent reads only the definition and memory" $name) }}{{ end }}
{{- range ($entry.tools.run | default list) }}
{{- if not (has (toString .) (list "dispatcher reply" "dispatcher task finish" "cmem recall" "cmem get")) }}{{ fail (printf "dreamer.questions.answerer: agent %s's tools.run names %q; the answering agent runs only dispatcher reply, dispatcher task finish, cmem recall and cmem get" $name (toString .)) }}{{ end }}
{{- end }}
{{- if not (has "dreamer" ($entry.writtenBy | default list)) }}{{ fail (printf "dreamer.questions.answerer: agent %s's writtenBy does not name dreamer, so the dreamer's questions could not be sent to it (ADR 0107)" $name) }}{{ end }}
{{- if not (and $.Values.dispatcher.enabled $.Values.dreamer.messages (eq (toString ($.Values.dreamer.lifecycle | default "")) "sessions")) }}{{ fail "dreamer.questions.answerer: the answer resumes the dreamer's run as a session of its task, which needs the dispatcher, dreamer.messages and dreamer.lifecycle: sessions" }}{{ end }}
{{- range $k := list "perDay" "budget" "withinMinutes" }}
{{- $n := get $q $k }}
{{- if not (and (or (kindIs "int" $n) (kindIs "int64" $n) (and (kindIs "float64" $n) (eq (float64 (int64 $n)) $n))) (ge (int64 $n) 1)) }}{{ fail (printf "dreamer.questions.%s is %s, a whole number from 1" $k (get (dict "perDay" "how many times a day the questions may go to the answering agent" "budget" "the budget, in weighted tokens, of the answering agent's task" "withinMinutes" "how long the answering agent has to answer, after which the questions go on to the owner") $k)) }}{{ end }}
{{- end }}
{{- $name -}}
{{- end }}
{{- end }}

{{- /*
The installation's definition laid out (ADR 0121): an init
container that clones the deployed bundle (ADR 0056, the ConfigMap
installation, mounted as volume bundle) into the volume tree, without its
history, the commit it is at in .deployed. A routine that may only read
files cannot open a bundle. The copy keeps no times or owners: those of the
volume's own directory are not this user's to set. It goes on, laying out nothing, where none was
deployed or it fails.
*/ -}}
{{- define "definition.layout" -}}
- name: definition
  {{- include "agent.jobImage" .root | nindent 2 }}
  command:
    - sh
    - -c
    - |
      b=/etc/installation/definition.bundle
      [ -s "$b" ] || { echo "no installation definition was deployed; nothing laid out"; exit 0; }
      git clone -q "$b" /definition/tree && git -C /definition/tree log -1 --format='%h %cI %s' > /definition/tree/.deployed &&
          rm -rf /definition/tree/.git && cp -dR /definition/tree/. /definition/ && rm -rf /definition/tree ||
          { echo "the installation definition could not be laid out" >&2; rm -rf /definition/tree; }
  env:
    - name: HOME
      value: /tmp
  resources:
    requests: {cpu: 10m, memory: 32Mi}
    limits: {memory: 256Mi}
  securityContext:
    allowPrivilegeEscalation: false
    runAsNonRoot: true
    capabilities:
      drop: ["ALL"]
  volumeMounts:
    - name: {{ .bundle }}
      mountPath: /etc/installation
      readOnly: true
    - name: {{ .tree }}
      mountPath: /definition
{{- end -}}

{{- /* The tool cache's tools (ADR 0123), checked, as their names
apart by spaces: AGENT_TOOLS, the wrappers agent-env puts first on PATH.
Empty where none is listed. */ -}}
{{- define "toolCache.names" -}}
{{- $known := list "name" "repository" "tag" "assets" "checksums" "smoke" "minAge" "pin" "keep" "skip" }}
{{- /* The platform's own commands and what they run by, which a tool's
wrapper first on PATH would take the place of (internal/toolcache's
Reserved). */ -}}
{{- $reserved := list "agent-attach" "agent-definition" "agent-env" "agent-open" "agent-resume" "agent-session" "agent-share" "agent-tool" "agent-view" "agent-wake" "backup-state" "bash" "child-harness" "claude" "cmem" "codex" "codex-check" "codex-credential" "codex-fetch" "dispatcher" "env" "harness-vet" "node" "notify-owner" "oauth-credential" "renew-credential" "run-routine" "session-tier" "sh" "usage-reading" "warm-harness" }}
{{- $names := list }}
{{- if and .Values.toolCache.tools (not (and (kindIs "float64" .Values.toolCache.stageMiB) (ge (int .Values.toolCache.stageMiB) 64))) }}{{ fail "toolCache.stageMiB is the job's scratch for downloads in MiB, a whole number from 64" }}{{ end }}
{{- range $i, $t := .Values.toolCache.tools }}
{{- if not (kindIs "map" $t) }}{{ fail (printf "toolCache.tools: entry %d is not a tool's entry" (add $i 1)) }}{{ end }}
{{- $who := printf "toolCache.tools: %s" ($t.name | default (printf "entry %d" (add $i 1)) | toString) }}
{{- range $word, $_ := $t }}{{ if not (has $word $known) }}{{ fail (printf "%s: %s is not a word the tool cache knows (%s)" $who $word (join ", " $known)) }}{{ end }}{{ end }}
{{- if not (regexMatch "^[A-Za-z0-9][A-Za-z0-9._-]*$" (toString $t.name)) }}{{ fail (printf "%s: the name is a command's name (letters, digits and ._-)" $who) }}{{ end }}
{{- if has (toString $t.name) $names }}{{ fail (printf "%s is listed twice" $who) }}{{ end }}
{{- if has (toString $t.name) $reserved }}{{ fail (printf "%s: the name is the platform's own command's, which a tool does not take the place of" $who) }}{{ end }}
{{- if or (not (regexMatch "^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$" (toString $t.repository))) (regexMatch "(^|/)\\.\\.?(/|$)" (toString $t.repository)) }}{{ fail (printf "%s: repository is OWNER/NAME on the code host" $who) }}{{ end }}
{{- if ne (len (splitList "{version}" (toString $t.tag))) 2 }}{{ fail (printf "%s: tag is the releases' tag with {version} where the version is" $who) }}{{ end }}
{{- if not (and (kindIs "map" $t.assets) $t.assets) }}{{ fail (printf "%s: assets names the binary for each architecture: {amd64: NAME, arm64: NAME}" $who) }}{{ end }}
{{- if not $t.checksums }}{{ fail (printf "%s: checksums names the release's checksum file" $who) }}{{ end }}
{{- if not (and (kindIs "slice" $t.smoke) $t.smoke) }}{{ fail (printf "%s: smoke is what the new binary is run with, a list: [--version]" $who) }}{{ end }}
{{- range $t.smoke }}{{ if not (kindIs "string" .) }}{{ fail (printf "%s: smoke's arguments are strings: quote %v" $who .) }}{{ end }}{{ end }}
{{- if and (hasKey $t "keep") (not (and (or (kindIs "int" $t.keep) (kindIs "int64" $t.keep) (and (kindIs "float64" $t.keep) (eq (float64 (int64 $t.keep)) $t.keep))) (ge (int64 $t.keep) 1))) }}{{ fail (printf "%s: keep is a whole number from 1" $who) }}{{ end }}
{{- if and (hasKey $t "minAge") (not (regexMatch "^([0-9]+(\\.[0-9]+)?(ns|us|ms|s|m|h))+$" (toString $t.minAge))) }}{{ fail (printf "%s: minAge is a duration: 30m, 2h" $who) }}{{ end }}
{{- if and (hasKey $t "pin") (not (kindIs "string" $t.pin)) }}{{ fail (printf "%s: pin is a version in quotes (\"1.20\"), which YAML would otherwise read as a number" $who) }}{{ end }}
{{- $version := "^[0-9]+(\\.[0-9]+)*([-+][0-9A-Za-z.-]+)?$" }}
{{- if and (hasKey $t "pin") (not (regexMatch $version (toString $t.pin))) }}{{ fail (printf "%s: pin is a version: \"1.20.3\"" $who) }}{{ end }}
{{- if hasKey $t "skip" }}
{{- if not (kindIs "slice" $t.skip) }}{{ fail (printf "%s: skip is a list of versions in quotes: [\"1.20.3\"]" $who) }}{{ end }}
{{- range $t.skip }}{{ if not (and (kindIs "string" .) (regexMatch $version (toString .))) }}{{ fail (printf "%s: skip is a list of versions in quotes: [\"1.20.3\"]" $who) }}{{ end }}{{ end }}
{{- if and (hasKey $t "pin") (has (toString $t.pin) $t.skip) }}{{ fail (printf "%s: pinned to a version it skips" $who) }}{{ end }}
{{- end }}
{{- $names = append $names (toString $t.name) }}
{{- end }}
{{- join " " $names }}
{{- end -}}

{{- /* The tool cache's job's pod (ADR 0123), as JSON: its labels,
its three containers, each with its command, variables and mounts, and its volumes.
tool-cache.yaml renders the pod from it, and the Job policy holds the
dispatcher's Job of the tool cache to it (dispatcher-admission.yaml), so
that the two cannot drift. */ -}}
{{- define "toolCache.pod" -}}
{{- $t := .Values.toolCache }}
{{- $stageMiB := int $t.stageMiB }}
{{- $config := dict "api" $t.api "keep" (int $t.keep) "stageBytes" (mul $stageMiB 1048576) "fetchSeconds" (div (int $t.deadlineSeconds) 2) "tools" $t.tools | toJson }}
{{- $egress := .Values.egress.enabled }}
{{- $proxy := list }}
{{- $ca := list }}
{{- if $egress }}
{{- $proxy = list (dict "name" "HTTPS_PROXY" "value" "http://egress:3128") (dict "name" "NO_PROXY" "value" "localhost,127.0.0.1,.svc,.svc.cluster.local") (dict "name" "EGRESS_CA" "value" "/etc/agent/egress/ca.crt") }}
{{- $ca = list (dict "name" "egress-ca" "mountPath" "/etc/agent/egress" "readOnly" true) }}
{{- end }}
{{- $tc := dict "name" "TOOL_CACHE" "value" $config }}
{{- $fetch := dict "name" "fetch" "command" (list "dispatcher" "ready" "--" "dispatcher" "tool-cache" "fetch" "--cache" "/cache" "--stage" "/stage")
    "env" (prepend $proxy $tc)
    "volumeMounts" (concat (list (dict "name" "cache" "mountPath" "/cache" "readOnly" true) (dict "name" "stage" "mountPath" "/stage")) $ca) }}
{{- $smoke := dict "name" "smoke" "command" (list "dispatcher" "tool-cache" "smoke" "--stage" "/stage" "--results" "/results")
    "env" (list $tc (dict "name" "HOME" "value" "/tmp"))
    "volumeMounts" (list (dict "name" "stage" "mountPath" "/stage" "readOnly" true) (dict "name" "results" "mountPath" "/results") (dict "name" "scratch" "mountPath" "/tmp")) }}
{{- $place := dict "name" "place" "command" (list "dispatcher" "tool-cache" "place" "--cache" "/cache" "--stage" "/stage" "--results" "/results")
    "env" (list $tc)
    "volumeMounts" (list (dict "name" "cache" "mountPath" "/cache") (dict "name" "stage" "mountPath" "/stage" "readOnly" true) (dict "name" "results" "mountPath" "/results" "readOnly" true)) }}
{{- $volumes := list (dict "name" "cache" "persistentVolumeClaim" (dict "claimName" "tool-cache"))
    (dict "name" "stage" "emptyDir" (dict "sizeLimit" (printf "%dMi" $stageMiB)))
    (dict "name" "results" "emptyDir" (dict "sizeLimit" "1Mi"))
    (dict "name" "scratch" "emptyDir" (dict "sizeLimit" "256Mi")) }}
{{- if $egress }}
{{- $volumes = append $volumes (dict "name" "egress-ca" "configMap" (dict "name" "egress-ca" "optional" true)) }}
{{- end }}
{{- /* Its pod's labels: the egress proxy's (app.kubernetes.io/component:
agent, as agents leave the cluster) and podLabels, never an agent's,
which the dispatcher would take the pod for (ADR 0123). */ -}}
{{- if hasKey (.Values.podLabels | default dict) "agent" }}{{ fail "podLabels: agent is the label an agent's pod is known by, which the tool cache's is not" }}{{ end }}
{{- $labels := merge (dict "app" "tool-cache" "app.kubernetes.io/component" "agent") (.Values.podLabels | default dict) }}
{{- dict "labels" $labels "initContainers" (list $fetch $smoke) "containers" (list $place) "volumes" $volumes | toJson }}
{{- end -}}
