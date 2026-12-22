{{- /* Helm merges maps recursively. Apply defaults only to legacy entries,
so a harness map replaces the complete tier, even on a built-in name. */ -}}
{{- define "tiers.entries" -}}
{{- $defaults := .Files.Get "files/default-tiers.yaml" | fromYaml }}
{{- $seam := .Files.Get "files/harness.json" | fromJson }}
{{- $out := dict }}
{{- range $name, $t := (.Values.tiers | default dict) }}
{{- if not (kindIs "map" $t) }}{{ fail (printf "tiers.%s must be a map" $name) }}{{ end }}
{{- $harnesses := keys (omit $t "model" "effort" "harness" "else" "split") | sortAlpha }}
{{- if not $harnesses }}
{{- $_ := set $out $name (mergeOverwrite (index $defaults $name | default dict) $t) }}
{{- else }}
{{- if ne (len $harnesses) (len $t) }}{{ fail (printf "tiers.%s: keep only harness names in a weighted tier" $name) }}{{ end }}
{{- $primary := first $harnesses }}
{{- if has "claude" $harnesses }}{{ $primary = "claude" }}{{ end }}
{{- $total := 0 }}
{{- range $h := $harnesses }}
{{- $path := printf "tiers.%s.%s" $name $h }}
{{- if not (hasKey $seam.efforts $h) }}{{ fail (printf "%s: unknown harness" $path) }}{{ end }}
{{- $v := index $t $h }}
{{- if not (and (kindIs "map" $v) (eq (len $v) 2) (kindIs "map" $v.config) (hasKey $v "weight")) }}{{ fail (printf "%s needs config and weight" $path) }}{{ end }}
{{- if or (not (kindIs "string" $v.config.model)) (and (hasKey $v.config "effort") (not (kindIs "string" $v.config.effort))) (omit $v.config "model" "effort") }}{{ fail (printf "%s.config takes model and optional effort" $path) }}{{ end }}
{{- if not (regexMatch "^[1-9][0-9]{0,4}$" (toJson $v.weight)) }}{{ fail (printf "%s.weight must be a positive integer" $path) }}{{ end }}
{{- $total = add $total (int $v.weight) }}
{{- $id := $name }}
{{- if ne $h $primary }}
{{- $id = printf "%s-%s" $name $h }}
{{- if or (hasKey $.Values.tiers $id) (hasKey $out $id) }}{{ fail (printf "%s: generated tier %s is already defined" $path $id) }}{{ end }}
{{- end }}
{{- $_ := set $out $id (set (deepCopy $v.config) "harness" $h) }}
{{- end }}
{{- if gt $total 10000 }}{{ fail (printf "tiers.%s: weights total more than 10000" $name) }}{{ end }}
{{- end }}
{{- end }}
{{- toJson $out }}
{{- end -}}

{{- /* Only the dispatcher makes draws. Pods, including older readers,
receive the complete flat set of fixed names without routing weights. */ -}}
{{- define "tiers.dispatcher" -}}
{{- $flat := include "tiers.json" . | fromJson }}
{{- $out := dict }}
{{- range $name, $raw := (.Values.tiers | default dict) }}
{{- $entry := index $flat $name }}
{{- if hasKey $raw ($entry.harness | default "claude") }}
{{- $_ := set $out $name $raw }}
{{- else }}
{{- $_ := set $out $name $entry }}
{{- end }}
{{- end }}
{{- if $out }}{{ toJson $out }}{{ end }}
{{- end -}}
