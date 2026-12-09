#!/usr/bin/env bash
# R6, a trial leaves no session volumes behind (ADR 0054, 0099): against a
# stand-in for kubectl that keeps a namespace's objects in a file, with no
# cluster.
#
#   scripts/check-trial-cleanup.sh
#
# Two trials are up. Of the first, a session's volume carries its label
# (as its dispatcher makes one now) and another none (as one built before
# made it), mounted by the trial's pod; the second's unlabelled volume is
# mounted by its pod too. Left in the namespace: an unlabelled session
# volume nobody mounts, one labelled with a trial that is gone, and a claim
# that is no session's. `list` names the trials that are up and the two
# claims that belong to none of them, and `list --claims` only those;
# `down` takes all of the first trial's, its unlabelled volume too, and
# nothing else; `down NAME` takes what the gone trial left.
set -euo pipefail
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
json.dump(objs, open(state, "w"))
FAKE
chmod +x "$dir/bin/kubectl"

obj() {  # KIND NAME LABELS-JSON [SPEC-JSON]
    printf '{"kind": "%s", "metadata": {"name": "%s", "creationTimestamp": "2026-12-09T10:00:00Z", "labels": %s}, "spec": %s}' "$1" "$2" "$3" "${4:-{\}}"
}
claim() { obj PersistentVolumeClaim "$1" "$2" '{"resources": {"requests": {"storage": "1Gi"}}}'; }
mounts() { printf '{"volumes": [{"name": "session", "persistentVolumeClaim": {"claimName": "%s"}}], "containers": []}' "$1"; }
{
    echo '['
    obj Deployment ct1-dispatcher '{"trial": "ct1"}'; echo ,
    obj Pod ct1-session-a '{"trial": "ct1", "lifecycle": "session"}' "$(mounts session-aaaa1111)"; echo ,
    claim session-aaaa1111 '{"lifecycle": "session", "session": "aaaa1111"}'; echo ,
    claim session-bbbb2222 '{"lifecycle": "session", "session": "bbbb2222", "trial": "ct1"}'; echo ,
    claim data-ct1-cmem-0 '{"trial": "ct1"}'; echo ,
    obj Deployment ct2-dispatcher '{"trial": "ct2"}'; echo ,
    obj Pod ct2-session-c '{"trial": "ct2", "lifecycle": "session"}' "$(mounts session-cccc3333)"; echo ,
    claim session-cccc3333 '{"lifecycle": "session", "session": "cccc3333"}'; echo ,
    claim session-dddd4444 '{"lifecycle": "session", "session": "dddd4444"}'; echo ,
    claim session-eeee5555 '{"lifecycle": "session", "session": "eeee5555", "trial": "gone"}'; echo ,
    claim data '{}'
    echo ']'
} > "$dir/cluster.json"
python3 -c 'import json,sys; json.load(open(sys.argv[1]))' "$dir/cluster.json" || die "the namespace's file is not JSON"

trial() { PATH="$dir/bin:$PATH" FAKE_CLUSTER="$dir/cluster.json" TRIAL_NAMESPACE=ns TRIAL_NAME=ct1 scripts/trial.sh none "$@"; }
names() { python3 -c 'import json,sys; print(" ".join(sorted(o["metadata"]["name"] for o in json.load(open(sys.argv[1])))))' "$dir/cluster.json"; }

out="$(trial list)" || die "list failed: $out"
grep -q '^ct1 ' <<<"$out" && grep -q '^ct2 ' <<<"$out" || die "list does not name the trials that are up: $out"
! grep -q '^gone ' <<<"$out" || die "list names as up a trial that left only a claim: $out"
grep -q '^2 claim(s) belong to no trial that is up, 2Gi asked in all:' <<<"$out" || die "list does not report the two claims of no trial that is up: $out"
grep -q '(no trial label) *2026-12-09 *1 ' <<<"$out" && grep -q 'gone  *2026-12-09 *1 ' <<<"$out" || die "list does not say whose the claims are: $out"
grep -qF 'scripts/trial.sh none down gone' <<<"$out" || die "list does not say how a gone trial's claims are taken: $out"
[ "$(trial list --claims | tr '\n' ' ')" = "session-dddd4444 session-eeee5555 " ] ||
    die "list --claims names $(trial list --claims | tr '\n' ' '); want session-dddd4444 session-eeee5555"

out="$(trial down)" || die "down failed: $out"
[ "$(names)" = "ct2-dispatcher ct2-session-c data session-cccc3333 session-dddd4444 session-eeee5555" ] ||
    die "after down the namespace has: $(names); want the other trial's, the claims of none and nothing of ct1"
grep -qx 'label persistentvolumeclaim session-aaaa1111 trial=ct1' <(sed 's/^--context none --namespace ns //' "$dir/cluster.json.calls") ||
    die "down did not label the unlabelled volume its own pod mounted"
! grep -q 'label .*session-cccc3333' "$dir/cluster.json.calls" || die "down labelled another trial's volume"

[ "$(trial list --claims | tr '\n' ' ')" = "session-dddd4444 session-eeee5555 " ] || die "after down, list --claims names $(trial list --claims | tr '\n' ' ')"
trial down gone >/dev/null || die "down gone failed"
[ "$(names)" = "ct2-dispatcher ct2-session-c data session-cccc3333 session-dddd4444" ] || die "after down gone the namespace has: $(names)"
echo "check-trial-cleanup: all passed"
