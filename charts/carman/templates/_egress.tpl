{{/* Whether the egress proxy holds the model's credential and meters model
use (ADR 0050): "true" or "". */}}
{{- define "egress.model" -}}
{{- $mode := .Values.agent.modelCredential | default "pod" }}
{{- if not (has $mode (list "pod" "both" "proxy")) }}{{ fail "agent.modelCredential is pod, both or proxy" }}{{ end }}
{{- if and (ne $mode "pod") (not .Values.egress.enabled) }}{{ fail "agent.modelCredential both or proxy needs egress.enabled" }}{{ end }}
{{- if and (ne $mode "pod") .Values.egress.closedTo (not .Values.agent.sandbox.api.addresses) }}{{ fail "agent.modelCredential both or proxy: the meter reads pods from the cluster's API, which egress.closedTo may close; name its addresses in agent.sandbox.api.addresses" }}{{ end }}
{{- if ne $mode "pod" }}true{{ end }}
{{- end -}}

{{/* The address ranges the proxy takes nobody to, as a JSON list: its own
(loopback, in every spelling an address has, and the unspecified address,
which a connection reaches the same machine by), link-local ones, and
whatever egress.closedTo names. */}}
{{- define "egress.refused" -}}
{{- $ranges := list "127.0.0.0/8" "0.0.0.0/8" "169.254.0.0/16" "::1/128" "::/128" "fe80::/10" "::ffff:0:0/96" }}
{{- range .Values.egress.closedTo }}
{{- if not (regexMatch "^[0-9a-fA-F:.]+/[0-9]+$" .) }}{{ fail (printf "egress.closedTo: %q is not a range of addresses (ADDRESS/BITS)" .) }}{{ end }}
{{- if not (has . $ranges) }}{{- $ranges = append $ranges . }}{{- end }}
{{- end }}
{{- $ranges | toJson }}
{{- end -}}

{{/* Codex under a ChatGPT plan (ADR 0148, decisions 2 and 3): the plan's
host is the meter's, as the model's is. What egress.codex gives, as JSON
{"enabled": BOOL, "upstream": URL, "renewals": [...]}: the meter's second
provider on, the address it sends the plan's requests to, and the renewal
of the sign-in (none where the upstream is not the plan's own host). The
proxy holds no Codex token: the meter reads the renewal's files. */}}
{{- define "egress.codex" -}}
{{- $c := .Values.egress.codex | default dict }}
{{- $out := dict "enabled" false "upstream" "" "renewals" list "refreshEvery" 0 }}
{{- /* What egress.watched was the plan's host's bucket: gone with it. */}}
{{- range (list "atMost" "atMostEvery") }}{{- if hasKey $c . }}{{ fail (printf "egress.codex.%s is gone: the bucket was egress.watched's, which is gone (ADR 0148, decision 3); the plan's host is the meter's now, which holds each agent to its proxyLimit (dispatcher limit). Take it out of the values" .) }}{{ end }}{{- end }}
{{- if and (hasKey $c "enabled") (not (kindIs "bool" $c.enabled)) }}{{ fail (printf "egress.codex.enabled is true or false, not %q" (toString $c.enabled)) }}{{ end }}
{{- if $c.enabled }}
{{- range $word, $_ := $c }}{{- if not (has $word (list "enabled" "secret" "account" "every" "upstream" "refreshOnRefusal")) }}{{ fail (printf "egress.codex: %q is not one of enabled, secret, account, every, upstream, refreshOnRefusal" $word) }}{{ end }}{{- end }}
{{- if not .Values.egress.enabled }}{{ fail "egress.codex needs egress.enabled: the plan's host is the egress proxy's meter's" }}{{ end }}
{{- if not (include "egress.model" .) }}{{ fail "egress.codex needs the meter beside the proxy (agent.modelCredential: proxy or both): the plan's host is the meter's, which holds the sign-in and counts what is used (ADR 0148, decision 3)" }}{{ end }}
{{- $upstream := toString ($c.upstream | default "https://chatgpt.com") }}
{{- if not (regexMatch "^https?://[A-Za-z0-9.-]+(:[0-9]+)?/?$" $upstream) }}{{ fail (printf "egress.codex.upstream: %q is an address, https://HOST[:PORT] (or http:// to one inside the cluster: a trial's stand-in or meter for trials)" $upstream) }}{{ end }}
{{- $upstream = trimSuffix "/" $upstream }}
{{- $_ := set $out "enabled" true }}
{{- $_ := set $out "upstream" $upstream }}
{{- if not (regexMatch "^([a-z0-9][a-z0-9-]{0,62})?$" (toString ($c.account | default ""))) }}{{ fail (printf "egress.codex.account: %q is a label: lowercase letters, digits and dashes" $c.account) }}{{ end }}
{{- if and (hasKey $c "every") (lt (int $c.every) 1) }}{{ fail "egress.codex.every is a number of 1 or more" }}{{ end }}
{{- range (include "egress.credentials" . | fromJsonArray) }}{{- if eq (lower (toString .host)) "chatgpt.com" }}{{ fail (printf "egress.credentials: %s is for chatgpt.com, which egress.codex gives the meter; take the entry out" .key) }}{{ end }}{{- end }}
{{- range (include "egress.credentials" . | fromJsonArray) }}{{- if has (toString .key) (list "codex" "codex-account") }}{{ fail (printf "egress.credentials: the key %s is egress.codex's (its listener and its renewal's files are named by it); give the credential another" (toString .key)) }}{{ end }}{{- end }}
{{- range .Values.egress.renewals }}{{- if or (has .key (list "codex" "codex-account")) (has "codex" (.also | default list)) (has "codex-account" (.also | default list)) }}{{ fail (printf "egress.renewals: %s: the keys codex and codex-account are egress.codex's" .key) }}{{ end }}{{- end }}
{{- if eq $upstream "https://chatgpt.com" }}
{{- $secret := $c.secret | default "codex-sign-in" }}
{{- if not (regexMatch "^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$" (toString $secret)) }}{{ fail (printf "egress.codex.secret: %q is not a secret's name" $secret) }}{{ end }}
{{- /* Mounted whole in the renewal's container: never a secret of the
chart's own, whose other keys it would be given. */}}
{{- if has $secret (list .Values.egress.credentialsSecret .Values.agent.modelSecret "egress-tls") }}{{ fail (printf "egress.codex.secret: %s is the chart's own secret; the sign-in has one of its own" $secret) }}{{ end }}
{{- range .Values.egress.renewals }}{{- if eq (toString .seed) $secret }}{{ fail (printf "egress.codex.secret: %s is the renewal %s's seed too; the sign-in has a secret of its own" $secret (toString .key)) }}{{ end }}{{- end }}
{{- /* The one refresher (ADR 0147): the sign-in taken once from the secret,
kept and renewed on the renewals' volume; it writes the account's id
beside the token, and the meter reads both from there. */}}
{{- $env := dict "CODEX_ACCOUNT_KEY" "codex-account" }}
{{- with $c.account }}{{- $_ := set $env "CODEX_ACCOUNT_NAME" . }}{{- end }}
{{- /* A sign-in the plan's host refuses is renewed at once, at the
meter's ask, at most once in so many minutes (ADR 0155);
0: only inside the renewal's margin, as before. */}}
{{- $every := 30 }}
{{- if hasKey $c "refreshOnRefusal" }}
{{- $r := $c.refreshOnRefusal }}
{{- if not (or (kindIs "float64" $r) (kindIs "int64" $r) (kindIs "int" $r)) }}{{ fail (printf "egress.codex.refreshOnRefusal: %v is whole minutes, 5 or more (0: off)" $r) }}{{ end }}
{{- if or (lt (float64 $r) 0.0) (ne (float64 (int $r)) (float64 $r)) (and (gt (int $r) 0) (lt (int $r) 5)) }}{{ fail (printf "egress.codex.refreshOnRefusal: %v is whole minutes, 5 or more (0: off)" $r) }}{{ end }}
{{- $every = int $r }}
{{- end }}
{{- if gt (int $every) 0 }}
{{- $_ := set $env "CODEX_METER_ASK" "/run/codex-ask/refresh" }}
{{- $_ := set $env "CODEX_METER_ASK_EVERY" (toString (mul (int $every) 60)) }}
{{- $_ := set $out "refreshEvery" (int $every) }}
{{- end }}
{{- $_ := set $out "renewals" (list (dict "key" "codex" "every" (int ($c.every | default 60)) "also" (list "codex-account") "command" (list "codex-credential" "token") "env" $env "seed" $secret)) }}
{{- end }}
{{- end }}
{{- toJson $out }}
{{- end -}}

{{/* The proxy's credentials and renewals: the values' and, for renewals,
what egress.codex adds, each as a JSON list. */}}
{{- /* The credentials the proxy holds or the meter keeps, one entry for
each host and key. An entry of the values says host and key; or, kept for
named agents, hosts: {HOST: KEY, ...}, several hosts with one for, allow
and until, a key under two hosts shared by them and a key under one put
on that host's requests alone (ADR 0168). Each entry here
says which of the values' it came from (group). */}}
{{- define "egress.credentials" -}}
{{- $out := list }}
{{- range $i, $e := .Values.egress.credentials | default list }}
{{- if not (kindIs "map" $e) }}{{ fail "egress.credentials: an entry is a map: host and key, and header, for, allow, until as it needs" }}{{ end }}
{{- /* An entry says host, key, header and for, or hosts in place of host
and key, and allow and until, and nothing else: a word mistyped ("For",
"fors", "Allow") would otherwise make a credential that is meant to be
kept, or limited, one that every agent has, or one with no limit. */}}
{{- range $word, $_ := $e }}{{- if not (has $word (list "host" "key" "header" "for" "hosts" "allow" "until" "headers")) }}{{ fail (printf "egress.credentials: an entry says %q, which is not one of host, key, header, for, hosts, allow, until, headers (for: [AGENT] keeps a credential for the agents named; the letters' case counts)" $word) }}{{ end }}{{- end }}
{{- $named := toString ($e.key | default "an entry") }}
{{- if and (not $e.key) (kindIs "map" ($e.hosts | default dict)) $e.hosts }}{{- $named = keys $e.hosts | sortAlpha | join ", " }}{{- end }}
{{- if and (or (hasKey $e "allow") (hasKey $e "until") (hasKey $e "hosts") (hasKey $e "headers")) (not (hasKey $e "for")) }}{{ fail (printf "egress.credentials: %s says allow, until, hosts or headers, which are for a credential kept for named agents alone: say for: [AGENT] too (ADR 0168)" $named) }}{{ end }}
{{- if and (hasKey $e "headers") (not (hasKey $e "allow")) }}{{ fail (printf "egress.credentials: %s says headers, the names a request may carry beside the usual where routes are named: say allow too" $named) }}{{ end }}
{{- if hasKey $e "headers" }}
{{- if or (not (kindIs "slice" $e.headers)) (not $e.headers) }}{{ fail (printf "egress.credentials: %s: headers is a list of header names, and not empty" $named) }}{{ end }}
{{- range $e.headers }}{{- if not (regexMatch "^[a-z0-9][a-z0-9-]*$" (toString .)) }}{{ fail (printf "egress.credentials: %s: headers: %q is not a header's name in lower case" $named (toString .)) }}{{ end }}{{- end }}
{{- end }}
{{- if hasKey $e "allow" }}
{{- if or (not (kindIs "slice" $e.allow)) (not $e.allow) }}{{ fail (printf "egress.credentials: %s: allow is a list of the requests it may be put on, [{method: PUT, path: /v1/x}, {method: GET, path: /v1/y/*}], and not empty (leave it out for any)" $named) }}{{ end }}
{{- range $e.allow }}
{{- if not (kindIs "map" .) }}{{ fail (printf "egress.credentials: %s: allow: each is {method: M, path: /P}" $named) }}{{ end }}
{{- range $w, $_ := . }}{{- if not (has $w (list "method" "path")) }}{{ fail (printf "egress.credentials: %s: allow: a route says %q; it says method and path alone" $named $w) }}{{ end }}{{- end }}
{{- if not (regexMatch "^[A-Z]{1,20}$" (toString .method)) }}{{ fail (printf "egress.credentials: %s: allow: %q is not a method in capitals (GET, PUT)" $named (toString .method)) }}{{ end }}
{{- $p := toString .path }}
{{- if or (not (regexMatch "^/([^/%?#;*\\\\]+/)*([^/%?#;*\\\\]+|[*])?$" $p)) (not (regexMatch "^[!-~]+$" $p)) (regexMatch "(^|/)[.]+(/|$)" $p) (regexMatch "[^/][*]$" $p) }}{{ fail (printf "egress.credentials: %s: allow: the path %q is exact (/v1/x) or a prefix (/v1/x/*): from /, plain (no %%, ?, #, ;, \\, space, //, and no segment of dots), and * only as the last segment" $named $p) }}{{ end }}
{{- end }}
{{- end }}
{{- if hasKey $e "until" }}
{{- $u := toString $e.until }}
{{- if not (regexMatch "^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\\.[0-9]+)?(Z|[+-][0-9]{2}:[0-9]{2})$" $u) }}{{ fail (printf "egress.credentials: %s: until is a time, as 2026-12-31T00:00:00Z; got %q" $named $u) }}{{ end }}
{{- if lt ((toDate "2006-01-02T15:04:05Z07:00" $u).Year) 2000 }}{{ fail (printf "egress.credentials: %s: until %s is not a time of the calendar" $named $u) }}{{ end }}
{{- if le ((toDate "2006-01-02T15:04:05Z07:00" $u).Unix) (now.Unix) }}{{ fail (printf "egress.credentials: %s: until %s has passed: the credential has ended; take the entry out, and its key out of the secret (ADR 0168)" $named $u) }}{{ end }}
{{- end }}
{{- if hasKey $e "hosts" }}
{{- if or (hasKey $e "host") (hasKey $e "key") }}{{ fail (printf "egress.credentials: %s says hosts and host or key: hosts, {HOST: KEY, ...}, says both" $named) }}{{ end }}
{{- if or (not (kindIs "map" $e.hosts)) (not $e.hosts) }}{{ fail "egress.credentials: hosts is a map, {HOST: KEY, ...}, and not empty" }}{{ end }}
{{- range $host := keys $e.hosts | sortAlpha }}
{{- if not (regexMatch "^[a-z0-9]([a-z0-9-]*[a-z0-9])?([.][a-z0-9]([a-z0-9-]*[a-z0-9])?)+$" $host) }}{{ fail (printf "egress.credentials: hosts: %q is not a host's name in lower case (no port, no scheme)" $host) }}{{ end }}
{{- $key := get $e.hosts $host }}
{{- if not (kindIs "string" $key) }}{{ fail (printf "egress.credentials: hosts: %s: its key is a name" $host) }}{{ end }}
{{- $one := omit $e "hosts" }}
{{- $_ := set $one "host" $host }}{{- $_ := set $one "key" $key }}{{- $_ := set $one "group" $i }}
{{- $out = append $out $one }}
{{- end }}
{{- else }}
{{- $out = append $out (merge (dict "group" $i) $e) }}
{{- end }}
{{- end }}
{{- $out | toJson }}
{{- end -}}
{{- define "egress.renewals" -}}
{{- concat (.Values.egress.renewals | default list) (get (include "egress.codex" . | fromJson) "renewals") | toJson }}
{{- end -}}

{{/* What the egress proxy runs on: see egress.yaml and ADR 0031. */}}
{{- define "egress.envoy" -}}
{{- $creds := include "egress.credentials" . | fromJsonArray }}
{{- $renewals := include "egress.renewals" . | fromJsonArray }}
{{- $codex := include "egress.codex" . | fromJson }}
{{- $model := include "egress.model" . }}
{{- $modelHost := .Values.egress.model.host }}
{{- $renewed := list }}{{- range $renewals }}{{- $renewed = append $renewed .key }}{{- range (.also | default list) }}{{- $renewed = append $renewed . }}{{- end }}{{- end }}
{{- /* A host may have more than one credential, each on a header of its
own (Authorization unless the entry names one): the host is answered once,
under the key of its first entry, and every entry of it is added there.
One with `for` is kept for the agents it names (ADR
0085): the proxy never holds it, and
asks the meter for it for a request that asks by name. */}}
{{- $hosts := list }}{{- $firsts := list }}{{- $set := list }}{{- $keys := list }}{{- $groups := dict }}{{- $names := list }}{{- $agents := list "dreamer" }}
{{- range .Values.agents }}{{- $agents = append $agents .name }}{{- end }}
{{- range $creds }}
{{- if or (not .host) (not .key) (not (kindIs "string" .host)) (not (kindIs "string" .key)) }}{{ fail "egress.credentials: an entry names its host and its key" }}{{ end }}
{{- if has (lower (.header | default "Authorization")) (list "host" "x-forwarded-for" "x-egress-host" "x-egress-caller" "x-egress-kept-grant" "x-egress-status" "x-http-method-override" "x-http-method" "x-method-override" "content-length" "transfer-encoding" "connection" "te" "upgrade") }}{{ fail (printf "egress.credentials: %s: a credential is not put in the header %s, which the proxy and the connection use" .key .header) }}{{ end }}
{{- /* One key, one entry: a key under two hosts of one entry's hosts is
shared by them; in two entries it would have two sets of limits. */}}
{{- if contains ".at." (toString .key) }}{{ fail (printf "egress.credentials: the key %s has .at. in it, which names the listener of a shared key at its second host" .key) }}{{ end }}
{{- if and (has .key $keys) (ne (toString (get $groups .key)) (toString .group)) }}{{ fail (printf "egress.credentials: two entries have the key %s (hosts: {HOST: KEY, ...} in one entry shares a key between hosts)" .key) }}{{ end }}
{{- $keys = append $keys .key }}{{- $_ := set $groups .key .group }}
{{- if hasKey . "for" }}
{{- if not $model }}{{ fail (printf "egress.credentials: %s is kept for named agents (for), which needs the meter beside the proxy: agent.modelCredential proxy or both" .key) }}{{ end }}
{{- if eq .host $modelHost }}{{ fail (printf "egress.credentials: %s is kept for named agents at %s, the model's own host, whose requests are the meter's (ADR 0050)" .key .host) }}{{ end }}
{{- if not (regexMatch "^[a-z0-9][a-z0-9-]{0,62}$" .key) }}{{ fail (printf "egress.credentials: %q is kept for named agents, who ask for it by its key: lowercase letters, digits and dashes" .key) }}{{ end }}
{{- if or (not (kindIs "slice" .for)) (not .for) }}{{ fail (printf "egress.credentials: %s: for is a list of agents, and not empty (leave it out for a credential every agent has)" .key) }}{{ end }}
{{- $key := .key }}{{- range .for }}{{- if not (has . $agents) }}{{ fail (printf "egress.credentials: %s is kept for %q, which is not an agent here (the agents are %s)" $key . (join ", " $agents)) }}{{ end }}{{- end }}
{{- if has .key $renewed }}{{ fail (printf "egress.credentials: %s is kept for named agents and cannot be one that is renewed" .key) }}{{ end }}
{{- else }}
{{- $on := printf "%s %s" .host (lower (.header | default "Authorization")) }}
{{- if has $on $set }}{{ fail (printf "egress.credentials: %s has two credentials for the header %s that every agent has; a second names another header (header: NAME) or the agents it is kept for (for: [AGENT])" .host (.header | default "Authorization")) }}{{ end }}
{{- $set = append $set $on }}
{{- end }}
{{- if not (regexMatch "^[A-Za-z][A-Za-z0-9-]*$" (.header | default "Authorization")) }}{{ fail (printf "egress.credentials: %s: header %q is not a header's name" .key .header) }}{{ end }}
{{- /* A host's listener and clusters are named for its first key, or,
where that key is shared and named another host's already, for it and
the host's place. */}}
{{- if not (has .host $hosts) }}{{- $hosts = append $hosts .host }}
{{- $name := .key }}{{- if has $name $names }}{{- $name = printf "%s.at.%d" .key (len $hosts) }}{{- end }}{{- $names = append $names $name }}
{{- $firsts = append $firsts (merge (dict "name" $name) .) }}{{- end }}
{{- end }}
{{- $ownRenewed := false }}{{- range $creds }}{{- if has .key $renewed }}{{- $ownRenewed = true }}{{- end }}{{- end }}
{{- if $ownRenewed }}
# A credential that is read again when its file changes is fetched as a
# discovered secret, and the proxy has to have a name to ask for one.
node: {id: egress, cluster: egress}
{{- end }}
{{- if or $creds $model }}
bootstrap_extensions:
  - name: envoy.bootstrap.internal_listener
    typed_config:
      "@type": type.googleapis.com/envoy.extensions.bootstrap.internal_listener.v3.InternalListener
{{- end }}
{{- if $model }}
# Where the meter, told to end, tells the proxy to close each connection as
# its answer ends (ADR 0178): a socket in the directory the two
# containers alone share, and no address.
admin:
  address:
    pipe: {path: /run/meter/admin.sock, mode: 384}
{{- end }}
static_resources:
  {{- if $creds }}
  secrets:
    {{- range $creds }}
    {{- if and (not (has .key $renewed)) (not (hasKey . "for")) }}
    - name: credential-{{ .key }}
      generic_secret:
        secret: {filename: /etc/envoy/credentials/{{ .key }}}
    {{- end }}
    {{- end }}
  {{- end }}
  listeners:
    - name: egress
      address:
        socket_address: {address: 0.0.0.0, port_value: 3128}
      filter_chains:
        - filters:
            - name: envoy.filters.network.http_connection_manager
              typed_config:
                "@type": type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager
                stat_prefix: egress
                # Python's standard library asks for its tunnel in HTTP/1.0,
                # which Envoy refuses unless told to accept it. Seen with a
                # cloud provider's command-line tool: "426 Upgrade Required".
                http_protocol_options: {accept_http_10: true}
                # One line for each connection an agent opened: when, to
                # where, how it ended, how long it was open and how much
                # went each way. Never what was said.
                access_log:
                  - name: envoy.access_loggers.stdout
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.access_loggers.stream.v3.StdoutAccessLog
                      log_format:
                        text_format_source:
                          inline_string: "%START_TIME% egress from={{ if $model }}%DOWNSTREAM_DIRECT_REMOTE_ADDRESS_WITHOUT_PORT%{{ else }}%DOWNSTREAM_REMOTE_ADDRESS_WITHOUT_PORT%{{ end }} %REQ(:METHOD)% %REQ(:AUTHORITY)% status=%RESPONSE_CODE% flags=%RESPONSE_FLAGS% ms=%DURATION% sent=%BYTES_RECEIVED% received=%BYTES_SENT%\n"
                route_config:
                  name: out
                  virtual_hosts:
                    - name: anywhere
                      domains: ["*"]
                      routes:
                        {{- range $firsts }}
                        # A tunnel to {{ .host }} ends here, at the listener
                        # that answers in its name and adds the credential.
                        - match:
                            connect_matcher: {}
                            headers:
                              - name: ":authority"
                                string_match: {exact: "{{ .host }}:443"}
                          route:
                            cluster: answer-{{ .name }}
                            timeout: 0s
                            upgrade_configs:
                              - upgrade_type: CONNECT
                                connect_config: {}
                        {{- end }}
                        {{- if $model }}
                        # A tunnel to the model's API ends at the listener
                        # that hands each request to the meter (ADR 0050).
                        - match:
                            connect_matcher: {}
                            headers:
                              - name: ":authority"
                                string_match: {exact: "{{ $modelHost }}:443"}
                          route:
                            cluster: answer-model
                            timeout: 0s
                            upgrade_configs:
                              - upgrade_type: CONNECT
                                connect_config: {}
                        {{- end }}
                        {{- if $codex.enabled }}
                        # A tunnel to the plan's host Codex asks ends at the
                        # listener that hands each request to the meter's
                        # second provider (ADR 0148, decision 3).
                        - match:
                            connect_matcher: {}
                            headers:
                              - name: ":authority"
                                string_match: {exact: "chatgpt.com:443"}
                          route:
                            cluster: answer-codex
                            timeout: 0s
                            upgrade_configs:
                              - upgrade_type: CONNECT
                                connect_config: {}
                        {{- end }}
                        # HTTPS: the client asks for a tunnel to a host.
                        - match: {connect_matcher: {}}
                          route:
                            cluster: outside
                            timeout: 0s
                            upgrade_configs:
                              - upgrade_type: CONNECT
                                connect_config: {}
                        - match: {prefix: "/"}
                          route: {cluster: outside, timeout: 0s}
                http_filters:
                  {{- if $model }}
                  # A tunnel that ends at a listener of the proxy's own loses
                  # where it came from; this carries the caller's address
                  # there, so that the listener knows which pod is asking
                  # (ADR 0050). The address of the connection itself, never
                  # one a header claims (X-Forwarded-For).
                  - name: envoy.filters.http.set_filter_state
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.filters.http.set_filter_state.v3.Config
                      on_request_headers:
                        - object_key: envoy.filters.listener.original_dst.remote_ip
                          format_string:
                            text_format_source: {inline_string: "%DOWNSTREAM_DIRECT_REMOTE_ADDRESS%"}
                          shared_with_upstream: ONCE
                  {{- end }}
                  - name: envoy.filters.http.dynamic_forward_proxy
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.filters.http.dynamic_forward_proxy.v3.FilterConfig
                      dns_cache_config:
                        {{- include "egress.dnsCache" . | nindent 24 }}
                      # The address the name resolved to, for the refusal below.
                      save_upstream_address: true
                  # The proxy takes nobody to itself, nor to what it is
                  # closed to (ADR 0087):
                  # refused by the address a tunnel or a request would go
                  # to, whatever name or spelling it was asked by. A tunnel
                  # that ends at a listener of the proxy's own has no such
                  # address and is not judged here.
                  - name: envoy.filters.http.rbac
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.filters.http.rbac.v3.RBAC
                      rules:
                        action: DENY
                        policies:
                          inside:
                            principals: [{any: true}]
                            permissions:
                              {{- range (include "egress.refused" . | fromJsonArray) }}
                              {{- $range := splitList "/" . }}
                              - matcher:
                                  name: envoy.rbac.matchers.upstream_ip_port
                                  typed_config:
                                    "@type": type.googleapis.com/envoy.extensions.rbac.matchers.upstream_ip_port.v3.UpstreamIpPortMatcher
                                    upstream_ip: {address_prefix: "{{ index $range 0 }}", prefix_len: {{ index $range 1 }}}
                              {{- end }}
                  - name: envoy.filters.http.router
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.filters.http.router.v3.Router
                upgrade_configs:
                  - upgrade_type: CONNECT
    {{- range $firsts }}
    # In the name of {{ .host }}: the agent's TLS ends here, with a
    # certificate from an authority of this installation; the credential is added;
    # and the request goes on to the real host over TLS that is checked
    # against the public authorities.
    {{- $host := .host }}
    {{- /* The credentials of this host that are kept for named agents. */}}
    {{- $kept := list }}{{- range $creds }}{{- if and (eq .host $host) (hasKey . "for") }}{{- $kept = append $kept . }}{{- end }}{{- end }}
    - name: answer-{{ .name }}
      internal_listener: {}
      {{- if $model }}
      # Where the tunnel came from, as the listener in front said.
      listener_filters:
        - name: envoy.filters.listener.original_dst
          typed_config:
            "@type": type.googleapis.com/envoy.extensions.filters.listener.original_dst.v3.OriginalDst
      {{- end }}
      filter_chains:
        - transport_socket:
            name: envoy.transport_sockets.tls
            typed_config:
              "@type": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.DownstreamTlsContext
              common_tls_context:
                alpn_protocols: ["http/1.1"]
                # The agent's end of the tunnel: post-quantum first, as
                # to the real host, where the agent's client offers it.
                tls_params:
                  ecdh_curves: [X25519MLKEM768, X25519, P-256]
                tls_certificates:
                  - certificate_chain: {filename: /etc/envoy/tls/tls.crt}
                    private_key: {filename: /etc/envoy/tls/tls.key}
          filters:
            - name: envoy.filters.network.http_connection_manager
              typed_config:
                "@type": type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager
                stat_prefix: answer_{{ .name }}
                {{- if $kept }}
                # HTTP/1 alone, as the TLS above offers: what the meter is
                # asked of is the request line the host is sent, with no
                # translation from HTTP/2 between (ADR 0168).
                codec_type: HTTP1
                {{- $limited := false }}{{- range $kept }}{{- if or .allow .until }}{{- $limited = true }}{{- end }}{{- end }}
                {{- if $limited }}
                # A header spelled with _ is one some hosts read as with -
                # (an override the meter would not see by its name).
                common_http_protocol_options: {headers_with_underscores_action: REJECT_REQUEST}
                {{- end }}
                {{- end }}
                {{- if $model }}
                # The caller is where the tunnel came from, as the listener
                # in front said; a header that claims otherwise is not
                # believed, and none is added.
                use_remote_address: true
                {{- if $kept }}
                # For the meter's answer about a kept credential, the
                # address is appended to X-Forwarded-For, after anything
                # the request claimed; it is taken off before the host
                # is called (the routes below).
                skip_xff_append: false
                {{- else }}
                skip_xff_append: true
                {{- end }}
                {{- end }}
                # With a credential attached, each request is on record:
                # what was asked of the host (the start of its path, which
                # may include a query), and how it answered. No headers,
                # no bodies.
                access_log:
                  - name: envoy.access_loggers.stdout
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.access_loggers.stream.v3.StdoutAccessLog
                      log_format:
                        text_format_source:
                          inline_string: "%START_TIME% egress credential={{ .key }} {{ if $model }}from=%DOWNSTREAM_REMOTE_ADDRESS_WITHOUT_PORT% {{ end }}%REQ(:METHOD)% %REQ(:AUTHORITY)%%REQ(:PATH):160% status=%RESPONSE_CODE% flags=%RESPONSE_FLAGS% ms=%DURATION%{{ if $kept }} asked=%ROUTE_NAME%{{ end }}\n"
                route_config:
                  name: real-{{ .name }}
                  virtual_hosts:
                    - name: host
                      domains: ["{{ .host }}", "{{ .host }}:443"]
                      routes:
                        {{- $key := .name }}
                        {{- range $kept }}
                        # A request that asks for {{ .key }} by name, which is
                        # kept for {{ join ", " .for }}: the meter is asked
                        # (the filter below), and what every agent has is
                        # not put on it.
                        - name: {{ .key }}
                          match:
                            prefix: "/"
                            headers:
                              - name: {{ .header | default "Authorization" | lower }}
                                string_match: {suffix: "held-by-the-egress-proxy.{{ .key }}"}
                          {{- if or .allow .until }}
                          # Limited (ADR 0168): a request lasts
                          # five minutes at most, so that its until bounds
                          # when its write is done, not only when it began;
                          # and a session the host hands back is not the
                          # agent's to use past the routes and the until.
                          route:
                            cluster: real-{{ $key }}
                            timeout: 0s
                            max_stream_duration: {max_stream_duration: 300s}
                          response_headers_to_remove: ["set-cookie", "set-cookie2"]
                          {{- else }}
                          route: {cluster: real-{{ $key }}, timeout: 0s}
                          {{- end }}
                          request_headers_to_remove: ["x-forwarded-for"]
                          typed_per_filter_config:
                            {{- range $creds }}
                            {{- if and (eq .host $host) (not (hasKey . "for")) }}
                            credential-{{ .key }}:
                              "@type": type.googleapis.com/envoy.config.route.v3.FilterConfig
                              disabled: true
                            {{- end }}
                            {{- end }}
                        {{- end }}
                        {{- if $kept }}
                        # A placeholder that names a credential not kept
                        # for this host: refused by the meter, and not
                        # given what every agent has in its place.
                        {{- $headers := list }}{{- range $kept }}{{- $headers = append $headers (.header | default "Authorization" | lower) }}{{- end }}
                        {{- range ($headers | uniq) }}
                        - name: not-kept
                          match:
                            prefix: "/"
                            headers:
                              - name: {{ . }}
                                string_match: {contains: "held-by-the-egress-proxy."}
                          route: {cluster: real-{{ $key }}, timeout: 0s}
                          request_headers_to_remove: ["x-forwarded-for"]
                          typed_per_filter_config:
                            {{- range $creds }}
                            {{- if and (eq .host $host) (not (hasKey . "for")) }}
                            credential-{{ .key }}:
                              "@type": type.googleapis.com/envoy.config.route.v3.FilterConfig
                              disabled: true
                            {{- end }}
                            {{- end }}
                        {{- end }}
                        {{- end }}
                        {{- if not $kept }}
                        - match: {prefix: "/"}
                          route: {cluster: real-{{ .name }}, timeout: 0s}
                        {{- else }}
                        - name: "-"
                          match: {prefix: "/"}
                          route: {cluster: real-{{ .name }}, timeout: 0s}
                          # A request that asks for nothing by name: the
                          # meter is not asked.
                          request_headers_to_remove: ["x-forwarded-for"]
                          typed_per_filter_config:
                            envoy.filters.http.ext_authz:
                              "@type": type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthzPerRoute
                              disabled: true
                          {{- end }}
                http_filters:
                  {{- if $kept }}
                  # The meter is asked whether the pod this came from is an
                  # agent the credential is kept for, and its answer's
                  # header is put on the request; anything but a yes is
                  # refused here, with the meter's words, and so is a meter
                  # that does not answer.
                  - name: envoy.filters.http.ext_authz
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthz
                      transport_api_version: V3
                      failure_mode_allow: false
                      # Every header: where a credential names its routes,
                      # the meter refuses a request that carries one not
                      # on its list (a host may take a path, a host or a
                      # method from a header).
                      allowed_headers:
                        patterns:
                          - {safe_regex: {regex: ".*"}}
                      http_service:
                        # Longer than the meter waits to know a pod that has
                        # just started (eight seconds).
                        server_uri: {uri: "http://kept", cluster: meter-kept, timeout: 10s}
                        path_prefix: /kept
                        authorization_request:
                          # Which host this listener answers for: its own
                          # word, not the request's.
                          headers_to_add:
                            - {key: x-egress-host, value: "{{ $host }}"}
                        authorization_response:
                          allowed_upstream_headers:
                            patterns:
                              {{- range $kept }}
                              - {exact: {{ .header | default "Authorization" | lower }}, ignore_case: true}
                              {{- end }}
                          # The meter's name for this use, kept as the
                          # request's metadata (never sent on), for the
                          # host's answer to be said to it below.
                          dynamic_metadata_from_headers:
                            patterns:
                              - {exact: x-egress-kept-grant}
                  # Each use is on record (ADR 0168): the meter
                  # wrote it before its yes; with the host's answer, the
                  # status is said to the meter, which records it. A
                  # request the meter was not asked of, or refused, has no
                  # grant and says nothing.
                  - name: envoy.filters.http.lua
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.filters.http.lua.v3.Lua
                      default_source_code:
                        inline_string: |
                          function envoy_on_response(handle)
                            local md = handle:streamInfo():dynamicMetadata():get("envoy.filters.http.ext_authz")
                            if md == nil or md["x-egress-kept-grant"] == nil then
                              return
                            end
                            handle:httpCall("meter-kept", {
                              [":method"] = "POST",
                              [":path"] = "/answered",
                              [":authority"] = "kept",
                              ["x-egress-kept-grant"] = md["x-egress-kept-grant"],
                              ["x-egress-status"] = handle:headers():get(":status"),
                            }, "", 5000, true)
                          end
                  {{- end }}
                  {{- range $creds }}
                  {{- if and (eq .host $host) (not (hasKey . "for")) }}
                  - name: credential-{{ .key }}
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.filters.http.credential_injector.v3.CredentialInjector
                      # Whatever the agent sent in its place is replaced.
                      overwrite: true
                      credential:
                        name: envoy.http.injected_credentials.generic
                        typed_config:
                          "@type": type.googleapis.com/envoy.extensions.http.injected_credentials.generic.v3.Generic
                          {{- if has .key $renewed }}
                          # One that is renewed beside the proxy is read again
                          # whenever its file is replaced. The file holds the
                          # value itself: the proxy does not notice a change
                          # in a file that such a file only points to.
                          credential:
                            name: credential-{{ .key }}
                            sds_config:
                              path_config_source:
                                path: /etc/envoy/renewed/{{ .key }}.yaml
                                watched_directory: {path: /etc/envoy/renewed}
                          {{- else }}
                          credential: {name: credential-{{ .key }}}
                          {{- end }}
                          header: {{ .header | default "Authorization" }}
                  {{- end }}
                  {{- end }}
                  - name: envoy.filters.http.router
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.filters.http.router.v3.Router
    {{- end }}
    {{- if $model }}
    # In the name of the model's API: the agent's TLS ends here, with the
    # installation's certificate, and every request goes to the meter
    # beside the proxy with the address it came from. The meter refuses a
    # caller that is no agent's pod, puts the credential on the rest, and
    # records what each used (ADR 0050). The proxy itself never has the
    # model's credential.
    - name: answer-model
      internal_listener: {}
      listener_filters:
        - name: envoy.filters.listener.original_dst
          typed_config:
            "@type": type.googleapis.com/envoy.extensions.filters.listener.original_dst.v3.OriginalDst
      filter_chains:
        - transport_socket:
            name: envoy.transport_sockets.tls
            typed_config:
              "@type": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.DownstreamTlsContext
              common_tls_context:
                alpn_protocols: ["http/1.1"]
                # The agent's end of the tunnel: post-quantum first, as
                # to the real host, where the agent's client offers it.
                tls_params:
                  ecdh_curves: [X25519MLKEM768, X25519, P-256]
                tls_certificates:
                  - certificate_chain: {filename: /etc/envoy/tls/tls.crt}
                    private_key: {filename: /etc/envoy/tls/tls.key}
          filters:
            - name: envoy.filters.network.http_connection_manager
              typed_config:
                "@type": type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager
                stat_prefix: answer_model
                # The caller is where the tunnel came from, as the listener
                # in front said: a header that claims otherwise
                # (X-Forwarded-For) is not believed, and none is added.
                use_remote_address: true
                skip_xff_append: true
                # An answer may pause while the model thinks.
                stream_idle_timeout: 900s
                access_log:
                  - name: envoy.access_loggers.stdout
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.access_loggers.stream.v3.StdoutAccessLog
                      log_format:
                        text_format_source:
                          inline_string: "%START_TIME% egress model from=%DOWNSTREAM_REMOTE_ADDRESS_WITHOUT_PORT% %REQ(:METHOD)% %REQ(:AUTHORITY)%%REQ(:PATH):160% status=%RESPONSE_CODE% flags=%RESPONSE_FLAGS% ms=%DURATION%\n"
                route_config:
                  name: model
                  virtual_hosts:
                    - name: host
                      domains: ["{{ $modelHost }}", "{{ $modelHost }}:443"]
                      routes:
                        - match: {prefix: "/"}
                          route: {cluster: meter, timeout: 0s}
                          # Whatever the agent put in this header is
                          # replaced: the address is the proxy's word.
                          request_headers_to_add:
                            - header: {key: x-egress-caller, value: "%DOWNSTREAM_REMOTE_ADDRESS_WITHOUT_PORT%"}
                              append_action: OVERWRITE_IF_EXISTS_OR_ADD
                http_filters:
                  - name: envoy.filters.http.router
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.filters.http.router.v3.Router
    {{- end }}
    {{- if $codex.enabled }}
    # In the name of the plan's host Codex asks (chatgpt.com): as for the
    # model's API, the agent's TLS ends here and every request goes to the
    # meter with the address it came from (ADR 0148, decision 3). The meter
    # puts the plan's sign-in on what it passes, counts the turns, answers
    # the account's settings itself and refuses the rest; the proxy holds
    # no Codex token.
    - name: answer-codex
      internal_listener: {}
      listener_filters:
        - name: envoy.filters.listener.original_dst
          typed_config:
            "@type": type.googleapis.com/envoy.extensions.filters.listener.original_dst.v3.OriginalDst
      filter_chains:
        - transport_socket:
            name: envoy.transport_sockets.tls
            typed_config:
              "@type": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.DownstreamTlsContext
              common_tls_context:
                alpn_protocols: ["http/1.1"]
                tls_params:
                  ecdh_curves: [X25519MLKEM768, X25519, P-256]
                tls_certificates:
                  - certificate_chain: {filename: /etc/envoy/tls/tls.crt}
                    private_key: {filename: /etc/envoy/tls/tls.key}
          filters:
            - name: envoy.filters.network.http_connection_manager
              typed_config:
                "@type": type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager
                stat_prefix: answer_codex
                # The caller is where the tunnel came from, as the listener
                # in front said: a header that claims otherwise
                # (X-Forwarded-For) is not believed, and none is added.
                use_remote_address: true
                skip_xff_append: true
                # An answer may pause while the model thinks.
                stream_idle_timeout: 900s
                # A WebSocket is let as far as the route below, which
                # answers it itself: without this, the proxy would refuse
                # it in a shape Codex does not take for "ask over HTTP".
                upgrade_configs:
                  - upgrade_type: websocket
                # Each request on record, and whether its answer reached the
                # pod saying the plan's kind, which the meter takes off
                # ("-": it did not; scripts/check-codex.sh reads it).
                access_log:
                  - name: envoy.access_loggers.stdout
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.access_loggers.stream.v3.StdoutAccessLog
                      log_format:
                        text_format_source:
                          inline_string: "%START_TIME% egress codex from=%DOWNSTREAM_REMOTE_ADDRESS_WITHOUT_PORT% %REQ(:METHOD)% %REQ(:AUTHORITY)%%REQ(:PATH):160% status=%RESPONSE_CODE% flags=%RESPONSE_FLAGS% ms=%DURATION% x-codex-plan-type=%RESP(x-codex-plan-type)%\n"
                route_config:
                  name: codex
                  virtual_hosts:
                    - name: host
                      domains: ["chatgpt.com", "chatgpt.com:443"]
                      routes:
                        # An upgrade of the connection (a WebSocket) is
                        # refused here, uncounted, with the answer on which
                        # Codex asks over HTTP at once: what passed inside
                        # one would be neither counted nor read.
                        - name: websocket
                          match:
                            prefix: "/"
                            headers: [{name: upgrade, present_match: true}]
                          direct_response:
                            status: 426
                            body: {inline_string: "{\"error\":{\"type\":\"websocket_refused\",\"code\":\"websocket_refused\",\"message\":\"the egress proxy takes no WebSocket at the plan's host: ask over HTTP\"}}\n"}
                          response_headers_to_add:
                            - header: {key: content-type, value: application/json}
                        - match: {prefix: "/"}
                          route: {cluster: meter-codex, timeout: 0s}
                          # Whatever the agent put in this header is
                          # replaced: the address is the proxy's word.
                          request_headers_to_add:
                            - header: {key: x-egress-caller, value: "%DOWNSTREAM_REMOTE_ADDRESS_WITHOUT_PORT%"}
                              append_action: OVERWRITE_IF_EXISTS_OR_ADD
                http_filters:
                  - name: envoy.filters.http.router
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.filters.http.router.v3.Router
    {{- end }}
  clusters:
    {{- range $firsts }}
    - name: answer-{{ .name }}
      load_assignment:
        cluster_name: answer-{{ .name }}
        endpoints:
          - lb_endpoints:
              - endpoint:
                  address:
                    envoy_internal_address:
                      server_listener_name: answer-{{ .name }}
      {{- if $model }}
      {{- include "egress.internalUpstream" . | nindent 6 }}
      {{- end }}
    - name: real-{{ .name }}
      type: LOGICAL_DNS
      dns_lookup_family: V4_ONLY
      {{- include "egress.resolver" . | nindent 6 }}
      {{- include "egress.connectTimeout" . | nindent 6 }}
      load_assignment:
        cluster_name: real-{{ .name }}
        endpoints:
          - lb_endpoints:
              - endpoint:
                  address:
                    socket_address: {address: {{ .host }}, port_value: 443}
      transport_socket:
        name: envoy.transport_sockets.tls
        typed_config:
          "@type": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.UpstreamTlsContext
          sni: {{ .host }}
          common_tls_context:
            # Said, not left to the proxy: as a client it offers TLS 1.2
            # at most unless told, and a host that takes only 1.3 then
            # refuses the connection (an alert, protocol version).
            # The key exchange: post-quantum first (a hybrid with X25519,
            # TLS 1.3 only), then the classical groups for hosts that do
            # not take it. The host chooses among those offered.
            tls_params:
              tls_minimum_protocol_version: TLSv1_2
              tls_maximum_protocol_version: TLSv1_3
              ecdh_curves: [X25519MLKEM768, X25519, P-256]
            validation_context:
              trusted_ca: {filename: /etc/ssl/certs/ca-certificates.crt}
              match_typed_subject_alt_names:
                - san_type: DNS
                  matcher: {exact: {{ .host }}}
    {{- end }}
    {{- if $model }}
    - name: answer-model
      load_assignment:
        cluster_name: answer-model
        endpoints:
          - lb_endpoints:
              - endpoint:
                  address:
                    envoy_internal_address:
                      server_listener_name: answer-model
      {{- include "egress.internalUpstream" . | nindent 6 }}
    # The meter, in the same pod: at a socket in a directory only the two
    # containers share, not at an address. What the meter is told of the
    # caller it believes, so nothing else may be able to tell it (ADR
    # 0087).
    - name: meter
      type: STATIC
      connect_timeout: 2s
      load_assignment:
        cluster_name: meter
        endpoints:
          - lb_endpoints:
              - endpoint:
                  address:
                    pipe: {path: /run/meter/model.sock}
    {{- if $codex.enabled }}
    - name: answer-codex
      load_assignment:
        cluster_name: answer-codex
        endpoints:
          - lb_endpoints:
              - endpoint:
                  address:
                    envoy_internal_address:
                      server_listener_name: answer-codex
      {{- include "egress.internalUpstream" . | nindent 6 }}
    # The meter's second provider, at a socket of its own beside the model's.
    - name: meter-codex
      type: STATIC
      connect_timeout: 2s
      load_assignment:
        cluster_name: meter-codex
        endpoints:
          - lb_endpoints:
              - endpoint:
                  address:
                    pipe: {path: /run/meter/codex.sock}
    {{- end }}
    {{- $anyKept := false }}{{- range $creds }}{{- if hasKey . "for" }}{{- $anyKept = true }}{{- end }}{{- end }}
    {{- if $anyKept }}
    # Where the meter answers for credentials kept for named agents: a
    # socket of its own in the same directory.
    - name: meter-kept
      type: STATIC
      connect_timeout: 2s
      load_assignment:
        cluster_name: meter-kept
        endpoints:
          - lb_endpoints:
              - endpoint:
                  address:
                    pipe: {path: /run/meter/kept.sock}
    {{- end }}
    {{- end }}
    - name: outside
      lb_policy: CLUSTER_PROVIDED
      {{- include "egress.connectTimeout" . | nindent 6 }}
      cluster_type:
        name: envoy.clusters.dynamic_forward_proxy
        typed_config:
          "@type": type.googleapis.com/envoy.extensions.clusters.dynamic_forward_proxy.v3.ClusterConfig
          dns_cache_config:
            {{- include "egress.dnsCache" . | nindent 12 }}
{{- end }}


{{/* How long the proxy waits for a host outside to take a connection.
Envoy's own default, 5s, turns a slow way out into failures: on a line
with a few hundred milliseconds of latency idle and seconds under load,
a connect that a client of its own would have waited out was answered
503 "upstream connect error ... connection timeout", and a notice fell
back to its second way. A client's own timeouts still bound the
request. */}}
{{- define "egress.connectTimeout" -}}
connect_timeout: 30s
{{- end -}}


{{/* How the proxy finds a host outside. Only by its own name: the pod's
search domains (the namespace's, the cluster's and the node's own) would
send every name through three or four lookups first, one after another,
the node's on the same slow way out; and a lookup is given 30s, not
Envoy's 5s, past which the host's name is refused (503, flags DF) and
the refusal kept a while. Both the filter's cache and the cluster's are
this one, as Envoy requires of two that share a name. */}}
{{- define "egress.resolver" -}}
typed_dns_resolver_config:
  name: envoy.network.dns_resolver.cares
  typed_config:
    "@type": type.googleapis.com/envoy.extensions.network.dns_resolver.cares.v3.CaresDnsResolverConfig
    dns_resolver_options: {no_default_search_domain: true}
{{- end -}}

{{- define "egress.dnsCache" -}}
name: outside
dns_lookup_family: V4_ONLY
dns_query_timeout: 30s
{{ include "egress.resolver" . }}
{{- end -}}


{{/* The proxy's container. With the meter it is a sidecar (an init container
that goes on running): the cluster ends it once the meter has ended. */}}
{{- define "egress.proxy" -}}
{{- $v := .root.Values.egress -}}
- name: envoy
  image: {{ $v.image }}
  imagePullPolicy: IfNotPresent
  {{- if .sidecar }}
  restartPolicy: Always
  {{- end }}
  args: ["-c", "/etc/envoy/envoy.yaml", "--log-level", "warn"]
  {{- if not .sidecar }}
  # Told to end, it stays while the network still sends it connections and
  # short requests end.
  lifecycle:
    preStop:
      sleep: {seconds: 10}
  {{- end }}
  ports:
    - name: proxy
      containerPort: 3128
  readinessProbe:
    tcpSocket: {port: proxy}
    periodSeconds: 5
  resources:
    {{- toYaml $v.resources | nindent 4 }}
  securityContext:
    allowPrivilegeEscalation: false
    readOnlyRootFilesystem: true
    capabilities:
      drop: ["ALL"]
  volumeMounts:
    - name: config
      mountPath: /etc/envoy
    {{- if .ownRenewed }}
    - name: renewed
      mountPath: /etc/envoy/renewed
      readOnly: true
    {{- end }}
    {{- if .own }}
    - name: credentials
      mountPath: /etc/envoy/credentials
      readOnly: true
    {{- end }}
    {{- if or .creds .model }}
    - name: tls
      mountPath: /etc/envoy/tls
      readOnly: true
    {{- end }}
    {{- if .model }}
    - name: meter-socket
      mountPath: /run/meter
    {{- end }}
{{- end -}}


{{/* A tunnel handed to a listener of the proxy's own carries what the
listener in front put on it: the caller's address. */}}
{{- define "egress.internalUpstream" -}}
transport_socket:
  name: envoy.transport_sockets.internal_upstream
  typed_config:
    "@type": type.googleapis.com/envoy.extensions.transport_sockets.internal_upstream.v3.InternalUpstreamTransport
    transport_socket:
      name: envoy.transport_sockets.raw_buffer
      typed_config:
        "@type": type.googleapis.com/envoy.extensions.transport_sockets.raw_buffer.v3.RawBuffer
{{- end -}}


{{/* The model's credential as an agent pod has it: the secret's, or, where
the egress proxy holds it (agent.modelCredential proxy, ADR 0050), a
placeholder that the proxy's meter replaces on every request. */}}
{{- define "agent.modelCredential" -}}
{{- $_ := include "egress.model" . -}}
- name: CLAUDE_CODE_OAUTH_TOKEN
{{- if eq (.Values.agent.modelCredential | default "pod") "proxy" }}
  value: {{ .Values.agent.modelPlaceholder | quote }}
# The same under a name the harness leaves in the commands it runs, for a
# child harness (child-harness): not a secret.
- name: AGENT_MODEL_PLACEHOLDER
  value: {{ .Values.agent.modelPlaceholder | quote }}
{{- else }}
  valueFrom:
    secretKeyRef:
      name: {{ .Values.agent.modelSecret }}
      key: token
{{- end }}
{{- end -}}
