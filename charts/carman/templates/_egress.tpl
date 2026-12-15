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

{{/* Codex under a ChatGPT plan (ADR 0148, decision 2): what egress.codex
adds to the proxy's credentials, renewals and watched hosts, as JSON
{"credentials": [...], "renewals": [...], "watched": [...]}, each empty
while it is off. The plan's host is the meter's in a later slice (ADR 0148,
A5); until then the proxy holds and bounds it as egress.watched does. */}}
{{- define "egress.codex" -}}
{{- $c := .Values.egress.codex | default dict }}
{{- $out := dict "credentials" list "renewals" list "watched" list }}
{{- if and (hasKey $c "enabled") (not (kindIs "bool" $c.enabled)) }}{{ fail (printf "egress.codex.enabled is true or false, not %q" (toString $c.enabled)) }}{{ end }}
{{- if $c.enabled }}
{{- range $word, $_ := $c }}{{- if not (has $word (list "enabled" "secret" "account" "every" "atMost" "atMostEvery")) }}{{ fail (printf "egress.codex: %q is not one of enabled, secret, account, every, atMost, atMostEvery" $word) }}{{ end }}{{- end }}
{{- if not .Values.egress.enabled }}{{ fail "egress.codex needs egress.enabled: the proxy holds the sign-in" }}{{ end }}
{{- $secret := $c.secret | default "codex-sign-in" }}
{{- if not (regexMatch "^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$" (toString $secret)) }}{{ fail (printf "egress.codex.secret: %q is not a secret's name" $secret) }}{{ end }}
{{- /* Mounted whole in the renewal's container: never a secret of the
chart's own, whose other keys it would be given. */}}
{{- if has $secret (list .Values.egress.credentialsSecret .Values.agent.modelSecret "egress-tls") }}{{ fail (printf "egress.codex.secret: %s is the chart's own secret; the sign-in has one of its own" $secret) }}{{ end }}
{{- range .Values.egress.renewals }}{{- if eq (toString .seed) $secret }}{{ fail (printf "egress.codex.secret: %s is the renewal %s's seed too; the sign-in has a secret of its own" $secret (toString .key)) }}{{ end }}{{- end }}
{{- if not (regexMatch "^([a-z0-9][a-z0-9-]{0,62})?$" (toString ($c.account | default ""))) }}{{ fail (printf "egress.codex.account: %q is a label: lowercase letters, digits and dashes" $c.account) }}{{ end }}
{{- range (list "every" "atMost" "atMostEvery") }}{{- if and (hasKey $c .) (lt (int (index $c .)) 1) }}{{ fail (printf "egress.codex.%s is a number of 1 or more" .) }}{{ end }}{{- end }}
{{- range .Values.egress.credentials }}{{- if eq (lower (toString .host)) "chatgpt.com" }}{{ fail (printf "egress.credentials: %s is for chatgpt.com, which egress.codex holds; take the entry out" .key) }}{{ end }}{{- end }}
{{- range .Values.egress.renewals }}{{- if or (has .key (list "codex" "codex-account")) (has "codex" (.also | default list)) (has "codex-account" (.also | default list)) }}{{ fail (printf "egress.renewals: %s: the keys codex and codex-account are egress.codex's" .key) }}{{ end }}{{- end }}
{{- range .Values.egress.watched }}{{- if eq (lower (toString .host)) "chatgpt.com" }}{{ fail "egress.watched: chatgpt.com is egress.codex's; take the entry out" }}{{ end }}{{- end }}
{{- $_ := set $out "credentials" (list (dict "host" "chatgpt.com" "key" "codex") (dict "host" "chatgpt.com" "key" "codex-account" "header" "ChatGPT-Account-ID")) }}
{{- /* The one refresher (ADR 0147): the sign-in taken once from the secret,
kept and renewed on the renewals' volume; it hands the proxy the account's
id itself. */}}
{{- $env := dict "CODEX_ACCOUNT_KEY" "codex-account" }}
{{- with $c.account }}{{- $_ := set $env "CODEX_ACCOUNT_NAME" . }}{{- end }}
{{- $_ := set $out "renewals" (list (dict "key" "codex" "every" (int ($c.every | default 60)) "also" (list "codex-account") "command" (list "codex-credential" "token") "env" $env "seed" $secret)) }}
{{- /* What a pod may ask of the plan's host (ADR 0148, decision 2, as
slice A3 found it): the model, counted; the model list, which names no
account; the account's settings, which name the person, answered here with
what Codex takes in their place; and nothing else, the plan's own usage
(the person, the account and the plan) among what is refused. The plan's
kind is taken off every answer; the log names the header, which shows it
taken off ("-") before the line is written. */}}
{{- $_ := set $out "watched" (list (dict "host" "chatgpt.com" "path" "/backend-api/codex/responses" "open" (list "/backend-api/codex/models") "answered" (dict "/backend-api/wham/settings/user" "{}") "strip" (list "x-codex-plan-type") "atMost" (int ($c.atMost | default 300)) "every" (int ($c.atMostEvery | default 86400)) "headers" (list "x-codex-primary-used-percent" "x-codex-primary-window-minutes" "x-codex-primary-reset-at" "x-codex-secondary-used-percent" "x-codex-secondary-window-minutes" "x-codex-secondary-reset-at" "x-codex-plan-type") "usage" (list "input_tokens" "cached_tokens" "output_tokens" "reasoning_tokens"))) }}
{{- end }}
{{- toJson $out }}
{{- end -}}

{{/* The proxy's credentials, renewals and watched hosts: the values' and
what egress.codex adds, each as a JSON list. */}}
{{- define "egress.credentials" -}}
{{- concat (.Values.egress.credentials | default list) (get (include "egress.codex" . | fromJson) "credentials") | toJson }}
{{- end -}}
{{- define "egress.renewals" -}}
{{- concat (.Values.egress.renewals | default list) (get (include "egress.codex" . | fromJson) "renewals") | toJson }}
{{- end -}}
{{- define "egress.watched" -}}
{{- concat (.Values.egress.watched | default list) (get (include "egress.codex" . | fromJson) "watched") | toJson }}
{{- end -}}

{{/* What the egress proxy runs on: see egress.yaml and ADR 0031. */}}
{{- define "egress.envoy" -}}
{{- $creds := include "egress.credentials" . | fromJsonArray }}
{{- $renewals := include "egress.renewals" . | fromJsonArray }}
{{- $watched := include "egress.watched" . | fromJsonArray }}
{{- $model := include "egress.model" . }}
{{- $modelHost := .Values.egress.model.host }}
{{- $renewed := list }}{{- range $renewals }}{{- $renewed = append $renewed .key }}{{- range (.also | default list) }}{{- $renewed = append $renewed . }}{{- end }}{{- end }}
{{- /* A host may have more than one credential, each on a header of its
own (Authorization unless the entry names one): the host is answered once,
under the key of its first entry, and every entry of it is added there.
One with `for` is kept for the agents it names (ADR
0085): the proxy never holds it, and
asks the meter for it for a request that asks by name. */}}
{{- $hosts := list }}{{- $firsts := list }}{{- $set := list }}{{- $keys := list }}{{- $agents := list "dreamer" }}
{{- range .Values.agents }}{{- $agents = append $agents .name }}{{- end }}
{{- range $creds }}
{{- /* An entry says host, key, header and for, and nothing else: a word
mistyped ("For", "fors") would otherwise make a credential that is meant
to be kept one that every agent has. */}}
{{- range $word, $_ := . }}{{- if not (has $word (list "host" "key" "header" "for")) }}{{ fail (printf "egress.credentials: an entry says %q, which is not one of host, key, header, for (for: [AGENT] keeps a credential for the agents named; the letters' case counts)" $word) }}{{ end }}{{- end }}
{{- if or (not .host) (not .key) (not (kindIs "string" .host)) (not (kindIs "string" .key)) }}{{ fail "egress.credentials: an entry names its host and its key" }}{{ end }}
{{- if has (lower (.header | default "Authorization")) (list "host" "x-forwarded-for" "x-egress-host" "x-egress-caller" "content-length" "transfer-encoding" "connection" "te" "upgrade") }}{{ fail (printf "egress.credentials: %s: a credential is not put in the header %s, which the proxy and the connection use" .key .header) }}{{ end }}
{{- if has .key $keys }}{{ fail (printf "egress.credentials: two entries have the key %s" .key) }}{{ end }}
{{- $keys = append $keys .key }}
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
{{- if not (has .host $hosts) }}{{- $hosts = append $hosts .host }}{{- $firsts = append $firsts . }}{{- end }}
{{- end }}
{{- /* A host the proxy itself holds and records (ADR 0147). */}}
{{- $watchedHosts := list }}
{{- range $watched }}
{{- range $word, $_ := . }}{{- if not (has $word (list "host" "path" "open" "answered" "strip" "atMost" "every" "headers" "usage")) }}{{ fail (printf "egress.watched: an entry says %q, which is not one of host, path, open, answered, strip, atMost, every, headers, usage" $word) }}{{ end }}{{- end }}
{{- if not (has .host $hosts) }}{{ fail (printf "egress.watched: %v has no credential here (egress.credentials); the proxy sees only the hosts it answers for" .host) }}{{ end }}
{{- if has .host $watchedHosts }}{{ fail (printf "egress.watched: two entries for %s" .host) }}{{ end }}
{{- $watchedHosts = append $watchedHosts .host }}
{{- range (prepend (.open | default list) .path) }}{{- if or (not (kindIs "string" .)) (not (regexMatch "^(/[A-Za-z0-9._~-]+)+$" (toString .))) }}{{ fail (printf "egress.watched: %v is not a path's first segments (from the first /, not ending in one; letters, digits and . _ ~ -)" .) }}{{ end }}{{- end }}
{{- $path := .path }}{{- range (.open | default list) }}{{- if hasPrefix $path . }}{{ fail (printf "egress.watched: the open path %s starts with the counted one (%s), and would be counted" . $path) }}{{ end }}{{- end }}
{{- if lt (int (.atMost | default 0)) 1 }}{{ fail (printf "egress.watched: %s: atMost is the bucket of counted requests, 1 or more" .host) }}{{ end }}
{{- if and (hasKey . "every") (lt (int .every) 1) }}{{ fail (printf "egress.watched: %s: every is the seconds the bucket is filled again over, 1 or more" .host) }}{{ end }}
{{- range (.headers | default list) }}{{- if not (regexMatch "^[a-z][a-z0-9-]*$" (toString .)) }}{{ fail (printf "egress.watched: %q is not a header's name in lower case" .) }}{{ end }}{{- end }}
{{- range (.usage | default list) }}{{- if not (regexMatch "^[a-z][a-z0-9_]*$" (toString .)) }}{{ fail (printf "egress.watched: %q is not a field's name (lower case, digits, _)" .) }}{{ end }}{{- end }}
{{- range $p, $body := (.answered | default dict) }}{{- if not (regexMatch "^/[A-Za-z0-9/._~-]*$" $p) }}{{ fail (printf "egress.watched: answered: %v is not a path (from the first /; letters, digits and / . _ ~ -)" $p) }}{{ end }}{{- if not (kindIs "string" $body) }}{{ fail (printf "egress.watched: answered: %s: the answer is a string, the body the proxy gives" $p) }}{{ end }}{{- end }}
{{- range $p, $_ := (.answered | default dict) }}{{- if hasPrefix $path $p }}{{ fail (printf "egress.watched: the answered path %s starts with the counted one (%s)" $p $path) }}{{ end }}{{- end }}
{{- range (.strip | default list) }}{{- if not (regexMatch "^[a-z][a-z0-9-]*$" (toString .)) }}{{ fail (printf "egress.watched: strip: %q is not a header's name in lower case" .) }}{{ end }}{{- end }}
{{- $host := .host }}{{- range $creds }}{{- if and (eq .host $host) (hasKey . "for") }}{{ fail (printf "egress.watched: %s has a credential kept for named agents (%s); a watched host has none" $host .key) }}{{ end }}{{- end }}
{{- end }}
{{- if $renewed }}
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
                            cluster: answer-{{ .key }}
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
    {{- $watch := dict }}{{- range $watched }}{{- if eq .host $host }}{{- $watch = . }}{{- end }}{{- end }}
    - name: answer-{{ .key }}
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
                stat_prefix: answer_{{ .key }}
                {{- if $watch }}
                # A watched host's paths are matched as they will be read:
                # dot segments and doubled slashes taken out, and a path
                # with an escaped slash refused.
                normalize_path: true
                merge_slashes: true
                path_with_escaped_slashes_action: REJECT_REQUEST
                # An answer may pause while the model thinks.
                stream_idle_timeout: 900s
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
                          inline_string: "%START_TIME% egress credential={{ .key }} {{ if $model }}from=%DOWNSTREAM_REMOTE_ADDRESS_WITHOUT_PORT% {{ end }}%REQ(:METHOD)% %REQ(:AUTHORITY)%%REQ(:PATH):160% status=%RESPONSE_CODE% flags=%RESPONSE_FLAGS% ms=%DURATION%{{ if $kept }} asked=%ROUTE_NAME%{{ end }}{{ if $watch }} counted=%ROUTE_NAME%{{ range $watch.headers }} {{ . }}=%RESP({{ . }})%{{ end }}{{ range $watch.usage }} {{ . }}=%DYNAMIC_METADATA(envoy.filters.http.lua:{{ . }})%{{ end }}{{ end }}\n"
                route_config:
                  name: real-{{ .key }}
                  virtual_hosts:
                    - name: host
                      domains: ["{{ .host }}", "{{ .host }}:443"]
                      {{- with $watch.strip }}
                      # Taken off every answer before the pod has it.
                      response_headers_to_remove: {{ toJson . }}
                      {{- end }}
                      routes:
                        {{- $key := .key }}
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
                        {{- if $watch }}
                        # What is counted at {{ $host }}: a bucket of {{ int $watch.atMost }},
                        # filled again over {{ int ($watch.every | default 86400) }} s; with it
                        # empty a request is refused here (429). Answers
                        # are asked for uncompressed, so that their use
                        # can be read.
                        # An upgrade of the connection (a WebSocket) at the
                        # counted path is refused before it is counted: what
                        # would pass inside one is neither counted nor read.
                        # Envoy refuses it by itself while this listener has
                        # no upgrade_configs; the route makes the log say
                        # so, and holds if one is ever added.
                        - name: "refused"
                          match:
                            prefix: "{{ $watch.path }}"
                            headers: [{name: upgrade, present_match: true}]
                          direct_response:
                            status: 403
                            body: {inline_string: "the egress proxy takes no upgrade of a connection at a counted path (egress.watched)\n"}
                          {{- if $watch.usage }}
                          typed_per_filter_config:
                            envoy.filters.http.lua:
                              "@type": type.googleapis.com/envoy.extensions.filters.http.lua.v3.LuaPerRoute
                              disabled: true
                          {{- end }}
                        {{- range $path, $body := ($watch.answered | default dict) }}
                        # Answered here, and not asked of the host: what the
                        # host would say names more than a pod is to learn.
                        - name: "answered"
                          match: {path: "{{ $path }}", headers: [{name: ":method", string_match: {exact: GET}}]}
                          direct_response:
                            status: 200
                            body: {inline_string: {{ $body | quote }}}
                          response_headers_to_add:
                            - header: {key: content-type, value: application/json}
                          {{- if $watch.usage }}
                          typed_per_filter_config:
                            envoy.filters.http.lua:
                              "@type": type.googleapis.com/envoy.extensions.filters.http.lua.v3.LuaPerRoute
                              disabled: true
                          {{- end }}
                        {{- end }}
                        - name: "yes"
                          match: {path_separated_prefix: "{{ $watch.path }}", headers: [{name: ":method", string_match: {exact: POST}}]}
                          route: {cluster: real-{{ .key }}, timeout: 0s}
                          request_headers_to_remove: ["accept-encoding"]
                          typed_per_filter_config:
                            envoy.filters.http.local_ratelimit:
                              "@type": type.googleapis.com/envoy.extensions.filters.http.local_ratelimit.v3.LocalRateLimit
                              stat_prefix: watched_{{ .key | replace "-" "_" }}
                              token_bucket: {max_tokens: {{ int $watch.atMost }}, tokens_per_fill: {{ int $watch.atMost }}, fill_interval: {{ int ($watch.every | default 86400) }}s}
                              filter_enabled: {default_value: {numerator: 100, denominator: HUNDRED}}
                              filter_enforced: {default_value: {numerator: 100, denominator: HUNDRED}}
                              response_headers_to_add:
                                - header: {key: x-egress-held, value: "the proxy's bucket of {{ int $watch.atMost }} for these is empty"}
                        {{- range ($watch.open | default list) }}
                        # Passes with the credential, not counted.
                        - name: "no"
                          match: {path_separated_prefix: "{{ . }}", headers: [{name: ":method", string_match: {exact: GET}}]}
                          route: {cluster: real-{{ $key }}, timeout: 0s}
                          {{- if $watch.usage }}
                          typed_per_filter_config:
                            envoy.filters.http.lua:
                              "@type": type.googleapis.com/envoy.extensions.filters.http.lua.v3.LuaPerRoute
                              disabled: true
                          {{- end }}
                        {{- end }}
                        # Nothing else at the host is asked with the credential.
                        - name: "refused"
                          match: {prefix: "/"}
                          direct_response:
                            status: 403
                            body: {inline_string: "the egress proxy passes only the paths named for this host (egress.watched)\n"}
                          {{- if $watch.usage }}
                          typed_per_filter_config:
                            envoy.filters.http.lua:
                              "@type": type.googleapis.com/envoy.extensions.filters.http.lua.v3.LuaPerRoute
                              disabled: true
                          {{- end }}
                        {{- else if not $kept }}
                        - match: {prefix: "/"}
                          route: {cluster: real-{{ .key }}, timeout: 0s}
                        {{- else }}
                        - name: "-"
                          match: {prefix: "/"}
                          route: {cluster: real-{{ .key }}, timeout: 0s}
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
                      allowed_headers:
                        patterns:
                          - {exact: x-forwarded-for, ignore_case: true}
                          {{- range $kept }}
                          - {exact: {{ .header | default "Authorization" | lower }}, ignore_case: true}
                          {{- end }}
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
                  {{- if $watch }}
                  # Holds nothing itself: the counted route above has the bucket.
                  - name: envoy.filters.http.local_ratelimit
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.filters.http.local_ratelimit.v3.LocalRateLimit
                      stat_prefix: watched_{{ .key | replace "-" "_" }}
                  {{- if $watch.usage }}
                  # Reads the named numbers from a counted answer as it
                  # streams by (those of its last "usage" object), for its
                  # line in the log. Nothing is kept back and nothing else
                  # is read. The numbers are the stream's word: an answer
                  # that carried a second such object would be read by it.
                  # The bucket counts the request whatever they say.
                  - name: envoy.filters.http.lua
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.filters.http.lua.v3.Lua
                      default_source_code:
                        inline_string: |
                          local fields = { {{- range $i, $f := $watch.usage }}{{ if $i }}, {{ end }}"{{ $f }}"{{- end }} }
                          -- The numbers are those of the answer's "usage"
                          -- object, the last one its stream carries: the
                          -- same names stand elsewhere in an answer (the
                          -- use of a tool, all zero) and are not it. One
                          -- that comes in pieces is read if it is under
                          -- 4096 bytes, which is all that is held.
                          function envoy_on_response(handle)
                            local tail = ""
                            for chunk in handle:bodyChunks() do
                              local text = tail .. chunk:getBytes(0, chunk:length())
                              local keep, from = #text - 15, 1
                              while true do
                                local s, e = text:find('"usage":%s*{', from)
                                if not s then break end
                                local depth, close = 0, nil
                                for i = e, #text do
                                  local c = text:byte(i)
                                  if c == 123 then depth = depth + 1 elseif c == 125 then depth = depth - 1 end
                                  if depth == 0 then close = i; break end
                                end
                                -- Not whole yet: kept until the next piece.
                                if not close then keep = math.min(keep, s); break end
                                local object = text:sub(e, close)
                                for _, field in ipairs(fields) do
                                  local n = object:match('"' .. field .. '":%s*(%d+)')
                                  -- Asked for anew each time: what Envoy hands a
                                  -- script is dead once the script has waited
                                  -- for the next piece of the answer.
                                  if n then handle:streamInfo():dynamicMetadata():set("envoy.filters.http.lua", field, n) end
                                end
                                from = close + 1
                              end
                              tail = text:sub(math.max(keep, #text - 4095, 1))
                            end
                          end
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
  clusters:
    {{- range $firsts }}
    - name: answer-{{ .key }}
      load_assignment:
        cluster_name: answer-{{ .key }}
        endpoints:
          - lb_endpoints:
              - endpoint:
                  address:
                    envoy_internal_address:
                      server_listener_name: answer-{{ .key }}
      {{- if $model }}
      {{- include "egress.internalUpstream" . | nindent 6 }}
      {{- end }}
    - name: real-{{ .key }}
      type: LOGICAL_DNS
      dns_lookup_family: V4_ONLY
      {{- include "egress.resolver" . | nindent 6 }}
      {{- include "egress.connectTimeout" . | nindent 6 }}
      load_assignment:
        cluster_name: real-{{ .key }}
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
