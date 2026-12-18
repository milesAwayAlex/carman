#!/usr/bin/env bash
# What the renewals beside the egress proxy (ADR 0035) run of
# deploy/agent: each script a renewal's container names in its command or
# its args, and each script those name in turn, a path on each line.
#
#   helm template ... --set egress.renewalImage=IMAGE --show-only templates/egress.yaml |
#       scripts/renewal-files.sh IMAGE
#
# Read from the chart as rendered, so that a renewal the chart adds (Codex's
# codex-credential) or the installation's values add (an
# oauth-credential) is counted without a list to keep: the containers are
# those that run IMAGE, which only the renewals do. A script is a file of
# deploy/agent that is executable (the image puts each on PATH); one is
# named by its name alone or by a path that ends in it. scripts/deploy.sh
# hashes what this lists to tell whether the renewals' image must change
# (and so the proxy restart); the dispatcher's own binary, which
# codex-credential calls to tell of a failed renewal, is not counted: it is
# built anew for most deploys, and its emit is a client of the dispatcher's
# API, which keeps what it takes.
set -euo pipefail
[ $# -eq 1 ] && [ -n "$1" ] || { echo "say: scripts/renewal-files.sh IMAGE < rendered-egress.yaml" >&2; exit 2; }
cd "$(dirname "$0")/.."

scripts=()
for f in deploy/agent/*; do
    [ -f "$f" ] && [ -x "$f" ] && scripts+=("${f##*/}")
done

# The words of the command and args of each container whose image is IMAGE.
# A container's fields are indented alike; a line indented less ends it.
named="$(awk -v want="$1" '
    { match($0, /^ */); indent = RLENGTH }
    image != "" && NF > 0 && indent < at { image = "" }
    $1 == "image:" || $1 == "-" && $2 == "image:" {
        v = $NF; gsub(/"/, "", v); image = v; at = indent + ($1 == "-" ? 2 : 0)
        next
    }
    image == want && ($1 == "command:" || $1 == "args:") { sub(/^ *(command|args): */, ""); print }
' | tr -c 'A-Za-z0-9._/-' '\n' | sed 's|.*/||' | sort -u)"

is_script() { local s; for s in ${scripts[@]+"${scripts[@]}"}; do [ "$s" = "$1" ] && return 0; done; return 1; }

found=() queue=()
while IFS= read -r word; do
    [ -n "$word" ] && is_script "$word" && queue+=("$word")
done <<<"$named"
# And the scripts those name, until there are no more.
while [ ${#queue[@]} -gt 0 ]; do
    name="${queue[0]}" queue=("${queue[@]:1}")
    case " ${found[*]:-} " in *" $name "*) continue ;; esac
    found+=("$name")
    for s in ${scripts[@]+"${scripts[@]}"}; do
        [ "$s" = "$name" ] || ! grep -qw -- "$s" "deploy/agent/$name" || queue+=("$s")
    done
done
[ ${#found[@]} -eq 0 ] || printf 'deploy/agent/%s\n' "${found[@]}" | sort
