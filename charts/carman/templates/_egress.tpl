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

{{/* What the egress proxy runs on: see egress.yaml and ADR 0031. */}}
{{- define "egress.envoy" -}}
{{- $creds := .Values.egress.credentials }}
{{- /* A host may have more than one credential, each on a header of its
own (Authorization unless the entry names one): the host is answered once,
under the key of its first entry, and every entry of it is added there. */}}
{{- $hosts := list }}{{- $firsts := list }}{{- $set := list }}
{{- range $creds }}
{{- $on := printf "%s %s" .host (lower (.header | default "Authorization")) }}
{{- if has $on $set }}{{ fail (printf "egress.credentials: %s has two credentials for the header %s; a second credential of a host names another header (header: NAME)" .host (.header | default "Authorization")) }}{{ end }}
{{- $set = append $set $on }}
{{- if not (regexMatch "^[A-Za-z][A-Za-z0-9-]*$" (.header | default "Authorization")) }}{{ fail (printf "egress.credentials: %s: header %q is not a header's name" .key .header) }}{{ end }}
{{- if not (has .host $hosts) }}{{- $hosts = append $hosts .host }}{{- $firsts = append $firsts . }}{{- end }}
{{- end }}
{{- $model := include "egress.model" . }}
{{- $modelHost := .Values.egress.model.host }}
{{- $renewed := list }}{{- range .Values.egress.renewals }}{{- $renewed = append $renewed .key }}{{- range (.also | default list) }}{{- $renewed = append $renewed . }}{{- end }}{{- end }}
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
    {{- if not (has .key $renewed) }}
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
                      dns_cache_config: {name: outside, dns_lookup_family: V4_ONLY}
                      # The address the name resolved to, for the refusal below.
                      save_upstream_address: true
                  # The proxy takes nobody to itself, nor to what it is
                  # closed to (ADR new-the-proxy-takes-nobody-to-itself):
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
                tls_certificates:
                  - certificate_chain: {filename: /etc/envoy/tls/tls.crt}
                    private_key: {filename: /etc/envoy/tls/tls.key}
          filters:
            - name: envoy.filters.network.http_connection_manager
              typed_config:
                "@type": type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager
                stat_prefix: answer_{{ .key }}
                {{- if $model }}
                # The caller is where the tunnel came from, as the listener
                # in front said; a header that claims otherwise is not
                # believed, and none is added.
                use_remote_address: true
                skip_xff_append: true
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
                          inline_string: "%START_TIME% egress credential={{ .key }} {{ if $model }}from=%DOWNSTREAM_REMOTE_ADDRESS_WITHOUT_PORT% {{ end }}%REQ(:METHOD)% %REQ(:AUTHORITY)%%REQ(:PATH):160% status=%RESPONSE_CODE% flags=%RESPONSE_FLAGS% ms=%DURATION%\n"
                route_config:
                  name: real-{{ .key }}
                  virtual_hosts:
                    - name: host
                      domains: ["{{ .host }}", "{{ .host }}:443"]
                      routes:
                        - match: {prefix: "/"}
                          route: {cluster: real-{{ .key }}, timeout: 0s}
                http_filters:
                  {{- $host := .host }}
                  {{- range $creds }}
                  {{- if eq .host $host }}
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
            tls_params:
              tls_minimum_protocol_version: TLSv1_2
              tls_maximum_protocol_version: TLSv1_3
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
    # new-the-proxy-takes-nobody-to-itself).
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
    {{- end }}
    - name: outside
      lb_policy: CLUSTER_PROVIDED
      cluster_type:
        name: envoy.clusters.dynamic_forward_proxy
        typed_config:
          "@type": type.googleapis.com/envoy.extensions.clusters.dynamic_forward_proxy.v3.ClusterConfig
          dns_cache_config: {name: outside, dns_lookup_family: V4_ONLY}
{{- end }}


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
