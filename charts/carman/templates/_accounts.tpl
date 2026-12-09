{{- /* An agent's Kubernetes account. An entry with a cloud identity of its
own (google.serviceAccount, and the installation's audience) has agent-NAME,
which that service account trusts for its pods; with account: OTHER it has
agent-OTHER instead, so that the trust the cloud side gives OTHER's pods
holds for its pods too, unchanged (ADR 0118). Any other entry has the
installation's shared account, agent. Who the agent is to the platform
does not follow: the dispatcher knows a pod by its label, the proxy and
the meter by the pod. */ -}}
{{- define "agent.account" -}}
{{- $a := .agent -}}
{{- if and (kindIs "map" $a.google) $a.google.serviceAccount .root.Values.cloud.google.audience -}}
agent-{{ $a.account | default $a.name }}
{{- else -}}
agent
{{- end -}}
{{- end -}}

{{- /* The accounts of the agents' own cloud identities, as JSON: each once,
by its name with the service account it is for, whichever entries claim
it, its own agent's or another's with account: (ADR 0118). The render fails
where entries that share an account name different service accounts, where
account: names an entry with no account of its own or one that takes
another's, where an entry with account: has no identity to share, and where
the account would be one the chart makes for itself. */ -}}
{{- define "agent.accounts" -}}
{{- $root := . }}
{{- $byName := dict }}
{{- range $root.Values.agents }}{{ $byName = set $byName (toString .name) . }}{{ end }}
{{- $accounts := dict }}
{{- range $root.Values.agents }}
{{- $who := toString .name }}
{{- if hasKey . "account" }}
{{- $to := toString .account }}
{{- if not (regexMatch "^[a-z0-9]([-a-z0-9]*[a-z0-9])?$" $to) }}{{ fail (printf "agent %s: account %q is not an agent's name: it names the agent whose Kubernetes account this one's pods run as (ADR 0118)" $who $to) }}{{ end }}
{{- if not (and (kindIs "map" .google) .google.serviceAccount) }}{{ fail (printf "agent %s: account: %s runs its pods as agent-%s for that account's cloud identity (ADR 0118); give the entry google: {serviceAccount: ...}, the same as %s's" $who $to $to $to) }}{{ end }}
{{- with get $byName $to }}
{{- if not (and (kindIs "map" .google) .google.serviceAccount) }}{{ fail (printf "agent %s: account: %s names an agent with no account of its own (no google.serviceAccount): there is no agent-%s to share" $who $to $to) }}{{ end }}
{{- if and (hasKey . "account") (ne (toString .account) $to) }}{{ fail (printf "agent %s: account: %s names an agent that itself runs as agent-%s; name that one" $who $to (toString .account)) }}{{ end }}
{{- end }}
{{- end }}
{{- if and (kindIs "map" .google) .google.serviceAccount $root.Values.cloud.google.audience }}
{{- $name := include "agent.account" (dict "agent" . "root" $root) }}
{{- /* The chart's own accounts of that form (warm.yaml), on or off. */}}
{{- if has $name (list "agent-warm") }}{{ fail (printf "agent %s: its pods would run as %s, an account the chart makes for its own job (warm.yaml), which would then share its cloud identity; name the agent%s otherwise (ADR 0118)" $who $name (ternary "'s account:" "" (hasKey . "account"))) }}{{ end }}
{{- $sa := toString .google.serviceAccount }}
{{- with get $accounts $name }}
{{- if ne (get . "serviceAccount") $sa }}{{ fail (printf "agents %s and %s: both run as %s, but name different cloud identities (google.serviceAccount %s and %s); an account is trusted for one" (get . "by") $who $name (get . "serviceAccount") $sa) }}{{ end }}
{{- else }}
{{- $accounts = set $accounts $name (dict "serviceAccount" $sa "by" $who) }}
{{- end }}
{{- end }}
{{- end }}
{{- $out := list }}
{{- range $name := keys $accounts | sortAlpha }}
{{- $out = append $out (dict "name" $name "serviceAccount" (get (get $accounts $name) "serviceAccount")) }}
{{- end }}
{{- toJson $out }}
{{- end -}}
