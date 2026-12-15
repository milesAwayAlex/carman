#!/usr/bin/env bash
# R6, a trial leaves no session volumes behind (ADR 0054, 0099): against a
# stand-in for kubectl that keeps a namespace's objects in a file, with no
# cluster.
#
#   scripts/check-trial-cleanup.sh
#
# Two trials are up, with session volumes labelled and not, and claims of
# no trial that is up beside them, some of which may still be in use (the
# namespace is described below). `list` names the trials and reports the
# claims, `list --claims` names only those nothing may still use, and
# reads no secret without a trial's label; `down` stops the trial's
# dispatcher, takes all of the first trial's, its unlabelled volume too,
# and nothing else; `down NAME` takes what the gone trial left. Where an
# installation runs, list names none of its volumes.
set -euo pipefail
. "$(dirname "$0")/harness.sh"
harness_none
cd "$(dirname "$0")/.."
die() { echo "check-trial-cleanup: $*" >&2; exit 1; }

dir="$(mktemp -d)"
trap 'rm -rf "$dir"' EXIT
mkdir -p "$dir/bin"
cat > "$dir/bin/kubectl" <<'FAKE'
#!/usr/bin/env python3
# As much of kubectl as trial.sh's list and down use, on one namespace kept
# as a JSON file (FAKE_CLUSTER). Each call is written to FAKE_CLUSTER.calls.
import json, os, sys
state = os.environ["FAKE_CLUSTER"]
args = sys.argv[1:]
with open(state + ".calls", "a") as f:
    f.write(" ".join(args) + "\n")
if os.environ.get("FAKE_FAIL") and os.environ["FAKE_FAIL"] in " ".join(args):
    sys.exit("error: the stand-in was told to fail")
opts, words, i = {}, [], 0
while i < len(args):
    a = args[i]
    if a in ("--context", "--namespace", "-l", "-o", "--timeout"):
        opts[a] = args[i + 1]
        i += 2
        continue
    if a.startswith("--"):
        k, _, v = a.partition("=")
        opts[k] = v
    else:
        words.append(a)
    i += 1
objs = json.load(open(state))
kinds = {"deployments": "Deployment", "statefulsets": "StatefulSet", "services": "Service", "configmaps": "ConfigMap",
         "secrets": "Secret", "cronjobs": "CronJob", "jobs": "Job", "pods": "Pod", "persistentvolumeclaims": "PersistentVolumeClaim",
         "persistentvolumeclaim": "PersistentVolumeClaim", "pvc": "PersistentVolumeClaim", "pod": "Pod", "serviceaccount": "ServiceAccount",
         "resourcequota": "ResourceQuota", "limitrange": "LimitRange"}
def selects(o, sel):
    labels = o["metadata"].get("labels", {})
    for term in filter(None, (sel or "").split(",")):
        if term.startswith("!"):
            if term[1:] in labels:
                return False
        elif "=" in term:
            k, v = term.split("=", 1)
            if labels.get(k) != v:
                return False
        elif term not in labels:
            return False
    return True
def matching(spec, name=None):
    ks = {kinds[k] for k in spec.split(",")}
    return [o for o in objs if o["kind"] in ks and (name is None or o["metadata"]["name"] == name) and selects(o, opts.get("-l"))]
verb = words[0]
if verb == "get":
    name = words[2] if len(words) > 2 else None
    found = matching(words[1], name)
    if name is not None and not found:
        sys.exit('Error from server (NotFound): %s "%s" not found' % (words[1], name))
    out = opts.get("-o", "")
    if out == "json":
        print(json.dumps({"apiVersion": "v1", "kind": "List", "items": found}))
    elif out == "name":
        for o in found:
            print(o["kind"].lower() + "/" + o["metadata"]["name"])
    elif out == "jsonpath={.metadata.labels.lifecycle}/{.metadata.labels.trial}":
        l = found[0]["metadata"].get("labels", {})
        sys.stdout.write("%s/%s" % (l.get("lifecycle", ""), l.get("trial", "")))
    elif out.startswith("jsonpath={range .items[*]}{range .spec.volumes[*]}{.persistentVolumeClaim.claimName}"):
        for o in found:
            for v in o["spec"].get("volumes", []):
                print(v.get("persistentVolumeClaim", {}).get("claimName", ""))
    else:
        sys.exit("the stand-in for kubectl does not know -o " + out)
elif verb == "label":
    o = matching(words[1], words[2])[0]
    k, v = words[3].split("=", 1)
    o["metadata"].setdefault("labels", {})[k] = v
elif verb == "delete":
    if not opts.get("-l"):
        sys.exit("the stand-in deletes only by a label")
    gone = matching(words[1])
    objs = [o for o in objs if not any(o is g for g in gone)]
else:
    sys.exit("the stand-in for kubectl does not know " + verb)
# Written whole and only when changed: list runs several at once.
if verb in ("label", "delete"):
    json.dump(objs, open(state + ".new", "w"))
    os.replace(state + ".new", state)
FAKE
chmod +x "$dir/bin/kubectl"

# The namespace: KIND NAME LABELS-JSON [made at] [the pod's phase and the
# claim it mounts], one object a line.
namespace() {
    python3 -c '
import json, sys
objs = []
for line in sys.stdin:
    if not line.strip():
        continue
    kind, name, labels, *rest = line.split()
    o = {"kind": kind, "metadata": {"name": name, "creationTimestamp": rest[0] if rest else "2026-12-09T10:00:00Z", "labels": json.loads(labels)}, "spec": {}}
    if kind == "PersistentVolumeClaim":
        o["spec"] = {"resources": {"requests": {"storage": "1Gi"}}}
    if kind == "Pod":
        o["status"] = {"phase": rest[1] if len(rest) > 1 else "Running"}
        o["spec"] = {"containers": [], "volumes": [{"name": "session", "persistentVolumeClaim": {"claimName": rest[2]}}] if len(rest) > 2 else []}
    if kind == "Secret":
        o["data"] = {"token": "c2VjcmV0"}
    objs.append(o)
json.dump(objs, open(sys.argv[1], "w"))
' "$1"
}
# Two trials are up since 12-09 10:00. Of the first, a session's volume
# carries its label (as its dispatcher makes one now) and another none (as
# one built before made it), mounted by the trial's pod; the second's
# unlabelled volume is mounted by its pod too. Left in the namespace: an
# unlabelled session volume from the day before that nobody mounts, one
# labelled with a trial that is gone, and a claim that is no session's,
# which are no trial's that is up; and two unlabelled ones that may still
# be in use: one from the day before that a pod of no trial mounts, and an
# idle one made since the trials came up, which may be a session of
# theirs between its pods. And a Job on a volume made before the label.
namespace "$dir/cluster.json" <<'NS'
Deployment ct1-dispatcher {"trial":"ct1"}
Secret ct1-dispatcher-tokens {"trial":"ct1"}
Pod ct1-session-a {"trial":"ct1","lifecycle":"session"} 2026-12-09T10:00:00Z Running session-aaaa1111
PersistentVolumeClaim session-aaaa1111 {"lifecycle":"session","session":"aaaa1111"}
PersistentVolumeClaim session-bbbb2222 {"lifecycle":"session","session":"bbbb2222","trial":"ct1"}
PersistentVolumeClaim data-ct1-cmem-0 {"trial":"ct1"}
Deployment ct2-dispatcher {"trial":"ct2"}
Pod ct2-session-c {"trial":"ct2","lifecycle":"session"} 2026-12-09T10:00:00Z Running session-cccc3333
PersistentVolumeClaim session-cccc3333 {"lifecycle":"session","session":"cccc3333"}
PersistentVolumeClaim session-dddd4444 {"lifecycle":"session","session":"dddd4444"} 2026-12-08T10:00:00Z
PersistentVolumeClaim session-eeee5555 {"lifecycle":"session","session":"eeee5555","trial":"gone"}
PersistentVolumeClaim data {}
Pod w-session-f {"lifecycle":"session"} 2026-12-08T10:00:00Z Running session-ffff6666
PersistentVolumeClaim session-ffff6666 {"lifecycle":"session","session":"ffff6666"} 2026-12-08T10:00:00Z
PersistentVolumeClaim session-gggg7777 {"lifecycle":"session","session":"gggg7777"} 2026-12-09T11:00:00Z
Secret another-agents-token {}
Job copy-1 {"lifecycle":"volume-job","volume":"copy-1"} 2026-12-08T10:00:00Z
NS

trial() { PATH="$dir/bin:$PATH" FAKE_CLUSTER="$dir/cluster.json" TRIAL_NAMESPACE=ns TRIAL_NAME=ct1 scripts/trial.sh none "$@"; }
names() { python3 -c 'import json,sys; print(" ".join(sorted(o["metadata"]["name"] for o in json.load(open(sys.argv[1])))))' "$dir/cluster.json"; }
calls() { sed 's/^--context none --namespace ns //' "$dir/cluster.json.calls"; }

out="$(trial list)" || die "list failed: $out"
grep -q '^ct1 ' <<<"$out" && grep -q '^ct2 ' <<<"$out" || die "list does not name the trials that are up: $out"
! grep -q '^gone ' <<<"$out" || die "list names as up a trial that left only a claim: $out"
grep -q '^2 claim(s) belong to no trial that is up, 2Gi asked in all:' <<<"$out" || die "list does not report the two claims of no trial that is up: $out"
grep -q '(no trial label) *2026-12-08 *1 ' <<<"$out" && grep -q 'gone  *2026-12-09 *1 ' <<<"$out" || die "list does not say whose the claims are: $out"
grep -qF 'scripts/trial.sh none down gone' <<<"$out" || die "list does not say how a gone trial's claims are taken: $out"
grep -q '^2 claim(s) of no trial that is up may still be in use' <<<"$out" || die "list does not report the two claims that may be in use: $out"
grep -qF 'session-ffff6666, mounted by pods that run: w-session-f' <<<"$out" || die "list does not say which pod mounts a claim: $out"
grep -qF '1 with no trial label, made since 2026-12-09T10:00:00Z' <<<"$out" || die "list does not hold back the idle volume made since the trials came up: $out"
grep -q '^1 Job(s) of sessions or their volumes carry no trial label' <<<"$out" || die "list does not report the unlabelled Job: $out"
[ "$(trial list --claims | tr '\n' ' ')" = "session-dddd4444 session-eeee5555 " ] ||
    die "list --claims names $(trial list --claims | tr '\n' ' '); want session-dddd4444 session-eeee5555, and not the two that may be in use"
! calls | grep '^get ' | grep secrets | grep -vq -- '-l trial' || die "list read secrets that carry no trial's label: $(calls | grep secrets)"
! trial list --claim >/dev/null 2>&1 || die "list took an argument it does not know"
! out="$(PATH="$dir/bin:$PATH" FAKE_CLUSTER="$dir/cluster.json" FAKE_FAIL=pods TRIAL_NAMESPACE=ns TRIAL_NAME=ct1 scripts/trial.sh none list --claims 2>/dev/null)" ||
    die "list --claims did not fail when the namespace could not be read"
[ -z "$out" ] || die "list --claims named $out when the namespace could not be read"

: > "$dir/cluster.json.calls"
out="$(trial down)" || die "down failed: $out"
[ "$(names)" = "another-agents-token copy-1 ct2-dispatcher ct2-session-c data session-cccc3333 session-dddd4444 session-eeee5555 session-ffff6666 session-gggg7777 w-session-f" ] ||
    die "after down the namespace has: $(names); want the other trial's, the claims of none and nothing of ct1"
grep -qx 'label persistentvolumeclaim session-aaaa1111 trial=ct1' <(calls) ||
    die "down did not label the unlabelled volume its own pod mounted"
! grep -q 'label .*session-cccc3333' <(calls) || die "down labelled another trial's volume"
[ "$(calls | grep -n -m1 '^delete deployments -l trial=ct1 ' | cut -d: -f1)" -lt "$(calls | grep -n -m1 '^label ' | cut -d: -f1)" ] ||
    die "down did not stop the trial's dispatcher before it labelled its volumes: $(calls)"

[ "$(trial list --claims | tr '\n' ' ')" = "session-dddd4444 session-eeee5555 " ] || die "after down, list --claims names $(trial list --claims | tr '\n' ' ')"
trial down gone >/dev/null || die "down gone failed"
[ "$(names)" = "another-agents-token copy-1 ct2-dispatcher ct2-session-c data session-cccc3333 session-dddd4444 session-ffff6666 session-gggg7777 w-session-f" ] || die "after down gone the namespace has: $(names)"

# Where an installation runs (its dispatcher is deployment/dispatcher, with
# no trial's label), its sessions' volumes carry no trial's label either:
# list names none of them, only a claim of a trial that is gone.
namespace "$dir/cluster.json" <<'NS'
Deployment dispatcher {}
PersistentVolumeClaim session-hhhh8888 {"lifecycle":"session","session":"hhhh8888"} 2026-12-08T10:00:00Z
PersistentVolumeClaim session-iiii9999 {"lifecycle":"session","session":"iiii9999","trial":"gone"} 2026-12-08T10:00:00Z
Job copy-2 {"lifecycle":"volume-job","volume":"copy-2"} 2026-12-08T10:00:00Z
NS
out="$(trial list)" || die "list failed where an installation runs: $out"
grep -qF '1 with no trial label in a namespace where an installation runs' <<<"$out" || die "list does not hold back the installation's volume: $out"
! grep -q 'Job(s)' <<<"$out" || die "list reports the installation's Job as a trial's: $out"
[ "$(trial list --claims | tr '\n' ' ')" = "session-iiii9999 " ] || die "where an installation runs, list --claims names $(trial list --claims | tr '\n' ' ')"
echo "check-trial-cleanup: all passed"
