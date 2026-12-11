#!/usr/bin/env bash
# Times restic against the sessions' store (docs/capacity.md): a backup, a
# restore and a dump of two sessions' volumes, a large one and a small one,
# and of 256 MiB that neither packs nor repeats, from a pod made as a
# session-tier Job's pod is (cronjob/session-tier's own template: image,
# account, secret, labels, resources), the volumes mounted read-only, and
# labelled made-by/place (DISPATCHER_PLACE, else host) as made by hand.
# Leaves nothing: the pod is deleted and the probe's snapshots (host
# capacity-probe) are forgotten; the nightly prune removes their data.
# Run where kubectl reaches the installation's namespace, with no copy
# running: it takes 15 to 20 minutes and writes up to the large volume's
# size into an emptyDir.
#
#   scripts/capacity-probe.sh CONTEXT NAMESPACE LARGE_PVC SMALL_PVC > probe-out.txt
#
# The volumes are named /lead and /director in the output, after the two
# kinds measured first.
set -euo pipefail
[ $# -eq 4 ] || { sed -n '2,17p' "$0" >&2; exit 2; }
ctx="$1" lead="$3" dir="$4"
K=(kubectl --context "$ctx" -n "$2")
echo "== when: $(date -u +%FT%TZ)"
echo "== node"; "${K[@]}" top node 2>&1 || true
echo "== tier pods running"; "${K[@]}" get pods -l app=session-tier --field-selector=status.phase=Running -o name 2>&1 || true
echo "== session volumes"; "${K[@]}" get pvc -o name | grep -c '/session-' || true
"${K[@]}" delete pod capacity-probe --ignore-not-found --wait=true >/dev/null
"${K[@]}" get cronjob/session-tier -o json | python3 -c '
import json, os, sys
lead, director = sys.argv[1:3]
t = json.load(sys.stdin)["spec"]["jobTemplate"]["spec"]["template"]
spec = t["spec"]
c = spec["containers"][0]
c["command"] = ["sleep", "7200"]
c.pop("args", None)
c.setdefault("volumeMounts", []).extend([
    {"name": "lead", "mountPath": "/lead", "readOnly": True},
    {"name": "director", "mountPath": "/director", "readOnly": True},
    {"name": "scratch", "mountPath": "/scratch"}])
spec.setdefault("volumes", []).extend([
    {"name": "lead", "persistentVolumeClaim": {"claimName": lead, "readOnly": True}},
    {"name": "director", "persistentVolumeClaim": {"claimName": director, "readOnly": True}},
    {"name": "scratch", "emptyDir": {}}])
spec["activeDeadlineSeconds"] = 7200
labels = dict(t.get("metadata", {}).get("labels", {}))
labels["probe"] = "capacity"
# Made by hand from the machine of the owner (ADR 0130 section 5): the
# host place owns it, so the sandbox owners watch does not tell it.
labels["made-by/place"] = os.environ.get("DISPATCHER_PLACE") or "host"
print(json.dumps({"apiVersion": "v1", "kind": "Pod",
    "metadata": {"name": "capacity-probe", "labels": labels}, "spec": spec}))
' "$lead" "$dir" | "${K[@]}" apply -f - >/dev/null
trap '"${K[@]}" delete pod capacity-probe --ignore-not-found --wait=false >/dev/null 2>&1 || true' EXIT
"${K[@]}" wait --for=condition=Ready pod/capacity-probe --timeout=180s >/dev/null
"${K[@]}" exec -i capacity-probe -- sh -s <<'INNER'
set -u
[ ! -r /usr/local/lib/agent-env ] || . /usr/local/lib/agent-env >/dev/null 2>&1 || true
export RESTIC_REPOSITORY="$BACKUP_REPOSITORY" RESTIC_CACHE_DIR=/scratch/cache RESTIC_PROGRESS_FPS=0.01
H="--host capacity-probe"
c2="-o s3.connections=2 --stuck-request-timeout 30s"
c5="-o s3.connections=5 --stuck-request-timeout 30s"
t() {  # LABEL COMMAND...: run it, say how long it took
    label="$1"; shift
    s="$(date +%s%N)"; "$@"; rc=$?; e="$(date +%s%N)"
    echo "TIMING $label rc=$rc ms=$(( (e - s) / 1000000 )) load=$(cut -d' ' -f1-3 /proc/loadavg)"
}
snap() { restic $c2 snapshots $H --tag "$1" --json 2>/dev/null | python3 -c 'import json,sys; s=json.load(sys.stdin); print(s[-1]["id"] if s else "")'; }
summary() { python3 -c '
import json, sys
for l in sys.stdin:
    try: d = json.loads(l)
    except ValueError: continue
    if d.get("message_type") == "summary":
        print("SUMMARY", {k: d.get(k) for k in ("files_new", "total_files_processed", "total_bytes_processed", "data_added", "data_added_packed", "total_duration")})'; }
echo "== restic $(restic version); nproc $(nproc); load $(cat /proc/loadavg)"
echo "== sizes (KiB) and files"
for v in /lead /director; do
    echo "$v: $(du -sk "$v" | cut -f1) KiB, $(find "$v" -type f | wc -l) files, $(find "$v" | wc -l) entries"
    echo "$v node_modules: $(find "$v" -type d -name node_modules -prune -print0 | xargs -0 -r du -skc | tail -n 1 | cut -f1) KiB, $(find "$v" -type d -name node_modules -prune -print0 | xargs -0 -r -I{} find {} -type f | wc -l) files"
    echo "$v .pnpm-store: $(find "$v" -type d -name .pnpm-store -prune -print0 | xargs -0 -r du -skc | tail -n 1 | cut -f1) KiB"
    echo "$v top:"; du -k -d 3 "$v" 2>/dev/null | sort -rn | head -n 12
done
echo "== a restic with an empty cache opens the repository (what every Job pays)"
t open-cold sh -c "restic $c2 snapshots $H >/dev/null"
t open-warm sh -c "restic $c2 snapshots $H >/dev/null"
echo "cache after open: $(du -sk /scratch/cache | cut -f1) KiB"
echo "== store bandwidth: 256 MiB that neither packs nor repeats"
head -c 268435456 /dev/urandom > /scratch/rand.bin
t rand-backup-c2 sh -c "restic $c2 backup $H --tag rand --json /scratch/rand.bin > /scratch/out.json"; summary < /scratch/out.json
r="$(snap rand)"; mkdir -p /scratch/r
t rand-restore-c2 restic $c2 restore "$r" --target /scratch/r/rand-c2 --quiet; rm -rf /scratch/r/rand-c2
t rand-restore-c5 restic $c5 restore "$r" --target /scratch/r/rand-c5 --quiet; rm -rf /scratch/r/rand-c5
rm -f /scratch/rand.bin
echo "== the director volume"
t director-backup-c2 sh -c "restic $c2 backup $H --tag director --json /director > /scratch/out.json"; summary < /scratch/out.json
d="$(snap director)"
t director-restore-c2 restic $c2 restore "$d" --target /scratch/r/director --quiet; rm -rf /scratch/r/director
t director-dump-c2 sh -c "restic $c2 dump --quiet $d / --archive tar | wc -c"
echo "== the lead volume, whole"
t lead-backup-c2 sh -c "restic $c2 backup $H --tag lead --json /lead > /scratch/out.json"; summary < /scratch/out.json
l="$(snap lead)"
t lead-restore-c2 restic $c2 restore "$l" --target /scratch/r/lead-c2 --quiet
echo "restored: $(du -sk /scratch/r/lead-c2 | cut -f1) KiB"; rm -rf /scratch/r/lead-c2
t lead-restore-c5 restic $c5 restore "$l" --target /scratch/r/lead-c5 --quiet; rm -rf /scratch/r/lead-c5
echo "== the lead volume read back by dump, as today, for 300 s at most (bytes of tar received)"
t lead-dump-c2-300s sh -c "timeout 300 restic $c2 dump --quiet $l / --archive tar | wc -c"
echo "== the lead volume without dependency directories"
t lead-nodeps-backup-c2 sh -c "restic $c2 backup $H --tag lead-nodeps --exclude node_modules --exclude .pnpm-store --json /lead > /scratch/out.json"; summary < /scratch/out.json
n="$(snap lead-nodeps)"
t lead-nodeps-restore-c2 restic $c2 restore "$n" --target /scratch/r/lead-nodeps --quiet
echo "restored: $(du -sk /scratch/r/lead-nodeps | cut -f1) KiB, $(find /scratch/r/lead-nodeps -type f | wc -l) files"; rm -rf /scratch/r/lead-nodeps
echo "== removing the probe's snapshots (and, as session-tier does, the locks restic takes as stale)"
restic $c2 unlock 2>&1 | tail -n 2
restic $c2 snapshots $H --compact 2>&1 | tail -n 8
ids="$(restic $c2 snapshots $H --json | python3 -c 'import json,sys; print(" ".join(s["id"] for s in json.load(sys.stdin)))')"
[ -z "$ids" ] || t forget restic $c2 forget --retry-lock 10m --quiet $ids
echo "left of host capacity-probe: $(restic $c2 snapshots $H --json | python3 -c 'import json,sys; print(len(json.load(sys.stdin)))') snapshots"
echo "== end: $(date -u +%FT%TZ) load $(cat /proc/loadavg)"
INNER
