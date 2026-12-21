# Shared by check-fallback and check-tier-split. Start the caller,
# owner client and volume maker for a trial with both harnesses.
maker="" forward=""
finish() {
    [ -z "$maker" ] || kill "$maker" 2>/dev/null || true
    [ -z "$forward" ] || kill "$forward" 2>/dev/null || true
    if [ "$keep" = --keep ]; then
        echo "the trial is kept: scripts/trial.sh $context down"
    else
        { scripts/trial.sh "$context" down >/dev/null || echo "the trial was not taken down; scripts/trial.sh $context list says what is left" >&2; }
    fi
}
trap finish EXIT
"${kube[@]}" rollout status "deployment/${pre}egress" --timeout=180s >/dev/null
"${kube[@]}" rollout status "deployment/${pre}model" --timeout=180s >/dev/null
# A pod of the trial's that may reach the stand-in, to set its standing.
image="$("${kube[@]}" get deployment "${pre}dispatcher" -o 'jsonpath={.spec.template.spec.containers[0].image}')"
"${kube[@]}" apply -f - >/dev/null <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: ${pre}caller
  labels: {made-by/place: "${DISPATCHER_PLACE:-host}", trial: "$name", app: "${pre}caller", agent: "caller"}
spec:
  securityContext: {runAsNonRoot: true, runAsUser: 10001, runAsGroup: 10001}
  containers:
    - name: main
      image: $image
      command: [sleep, "7200"]
      resources: {requests: {cpu: 10m, memory: 16Mi}, limits: {memory: 64Mi}}
EOF
"${kube[@]}" wait --for=condition=Ready "pod/${pre}caller" --timeout=180s >/dev/null || die "the caller pod did not start"
sleep 2 # the network knows a new pod a moment after it starts
standing() {
    "${kube[@]}" exec "${pre}caller" -- sh -c "wget -q -O - --header 'content-type: application/json' --post-data '$1' http://${pre}model:8080/stand-in/standing" >/dev/null ||
        die "the stand-in's standing was not set: $1"
}

# The owner's client, from this checkout, through one forwarded port.
mkdir -p "$work/bin"
bin="$(cd "$work/bin" && pwd)"
CGO_ENABLED=0 go build -o "$bin/" ./cmd/dispatcher || die "the client did not build"
port="$("${kube[@]}" get service "${pre}dispatcher" -o 'jsonpath={.spec.ports[0].port}')"
"${kube[@]}" port-forward "service/${pre}dispatcher" ":$port" > "$work/forward.log" 2>&1 &
forward=$!
for _ in $(seq 50); do
    durl="$(sed -n 's|^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*|http://127.0.0.1:\1|p' "$work/forward.log" | head -1)"
    [ -z "$durl" ] || break
    sleep 0.2
done
[ -n "$durl" ] || die "could not forward a port to the trial's dispatcher"
token_file=".local/trial/$name/dispatcher-owner.token"
[ -s "$token_file" ] || die "no owner token at $token_file"
owner() {
    (unset DISPATCHER_SESSION CLAUDE_CODE_SESSION_ID DISPATCHER_PLACE
     DISPATCHER_IDENTITY=/dev/null DISPATCHER_URL="$durl" DISPATCHER_TOKEN="$(tr -d '\n' < "$token_file")" "$bin/dispatcher" "$@")
}
events() { owner log --type "$1" --last 300; }
await() {  # SECONDS TYPE WORDS...: the latest event of the type with all the words
    local within="$1" type="$2" out; shift 2
    for _ in $(seq $((within / 3))); do
        out="$(events "$type" 2>/dev/null || true)"
        for w in "$@"; do out="$(grep -F -- "$w" <<<"$out" || true)"; done
        [ -z "$out" ] || { tail -1 <<<"$out"; return 0; }
        sleep 3
    done
    die "no $type with $* within ${within}s; the log has:
$(owner log --last 60 | cut -c1-320)"
}
volume_of() { grep -o '"volume":"session-[0-9a-f-]*"' <<<"$1" | head -1 | cut -d'"' -f4; }
make_volumes() {  # the volumes the dispatcher names, made here, and deleted where it leaves them
    local seen="$work/volumes.seen" line vol
    touch "$seen"
    while true; do
        events lifecycle.session.volume 2>/dev/null | grep -F 'elsewhere' | while read -r line; do
            vol="$(volume_of "$line")"
            [ -n "$vol" ] && ! grep -qxF "make $vol" "$seen" || continue
            printf 'apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: %s, labels: {trial: "%s", lifecycle: session}}\nspec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}\n' "$vol" "$name" |
                "${kube[@]}" apply -f - >/dev/null && echo "make $vol" >> "$seen" && echo "  (made the volume $vol)"
        done || true
        events lifecycle.session.volume.deleted 2>/dev/null | grep -F '"left"' | while read -r line; do
            vol="$(volume_of "$line")"
            [ -n "$vol" ] && ! grep -qxF "delete $vol" "$seen" || continue
            "${kube[@]}" delete pvc "$vol" --wait=false >/dev/null 2>&1 && echo "delete $vol" >> "$seen"
        done || true
        sleep 3
    done
}
make_volumes &
maker=$!
b64() { base64 -w0 2>/dev/null || base64 | tr -d '\n'; }
use() { printf 'stand-in: when "%s" use Bash {"command":"echo %s | base64 -d | sh"}' "$1" "$(b64)"; }
task_of() { grep -o 't[0-9]\{4\}-[0-9]\{4\}-[0-9a-f]\{8\}' <<<"$1" | head -1; }
