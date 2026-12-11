#!/usr/bin/env python3
# Reads a dump of the dispatcher's log and prints, by agent: the sessions
# started each day and in the busiest hours, how long they lasted, how many
# had a pod at once, and each cold copy kept (bytes, files, seconds) and
# failed (docs/capacity.md).
#
#   n=0; while :; do dispatcher log --after $n --limit 1000 > page; [ -s page ] || break
#       cat page >> log.txt; n=$(tail -n 1 page | awk '{print $1}'); done
#   scripts/capacity-sessions.py log.txt [SINCE as 2026-12-07T23:00:00Z]
import json, sys, collections, datetime as dt, statistics as st
def ts(s): return dt.datetime.strptime(s, "%Y-%m-%dT%H:%M:%SZ")
ev = []
for line in open(sys.argv[1], errors="replace"):
    p = line.rstrip("\n").split(None, 5)
    if len(p) < 6: continue
    try: d = json.loads(p[5][p[5].index("{"):])
    except Exception: d = {}
    # columns: n, time, type, subject, source, data  (source may hold a space-free word)
    ev.append((int(p[0]), ts(p[1]), p[2], p[3], d))
since = ts(sys.argv[2]) if len(sys.argv) > 2 else min(e[1] for e in ev)
agent = {}      # session -> agent
task = {}
for n, t, typ, sub, d in ev:
    if typ == "session.started" and d.get("agent"): agent.setdefault(d["id"], d["agent"])
    if typ.startswith("lifecycle.session") and d.get("task"): task.setdefault(sub, d["task"])
S = collections.defaultdict(dict)
for n, t, typ, sub, d in ev:
    s = S[sub]
    if typ == "lifecycle.session.started": s.setdefault("started", t)
    elif typ == "lifecycle.session.ended": s["ended"] = t; s["why"] = d.get("reason")
    elif typ == "lifecycle.session.pod": s.setdefault("pods", []).append([t, None])
    elif typ == "lifecycle.session.hot":
        if s.get("pods") and s["pods"][-1][1] is None: s["pods"][-1][1] = t
    elif typ == "lifecycle.session.cold.copying": s.setdefault("copying", []).append(t)
    elif typ == "lifecycle.session.cold.failed": s.setdefault("failed", []).append((t, d.get("detail", {}).get("error", "")[:160]))
    elif typ == "lifecycle.session.cold":
        det = d.get("detail", {}); s["cold"] = (t, det.get("bytes"), det.get("files"))
    elif typ == "lifecycle.session.volume.deleted": s["deleted"] = t
    elif typ == "lifecycle.session.waiting": s["waits"] = s.get("waits", 0) + 1
lifec = {k: v for k, v in S.items() if "started" in v and v["started"] >= since}
print("sessions started since", since, ":", len(lifec))
by = collections.Counter(agent.get(k, "?") for k in lifec)
print("by agent:", dict(by))
days = collections.defaultdict(collections.Counter); hours = collections.defaultdict(collections.Counter)
for k, v in lifec.items():
    a = agent.get(k, "?"); days[v["started"].strftime("%m-%d")][a] += 1; hours[v["started"].strftime("%m-%d %H")][a] += 1
print("\nstarted per day (UTC):")
for d_ in sorted(days): print(" ", d_, dict(days[d_]))
print("\nbusiest hours, sessions started (UTC):")
for a in sorted(by):
    top = sorted(((c[a], h) for h, c in hours.items() if c[a]), reverse=True)[:5]
    allh = [c[a] for c in hours.values() if c[a]]
    print(f"  {a}: top {top}; median of the hours with any {st.median(allh)}; hours with any {len(allh)}")
tot = sorted(((sum(c.values()), h) for h, c in hours.items()), reverse=True)[:6]
print("  all:", tot)
# life of a session: start to end
print("\nsession length, start to its end (minutes):")
for a in sorted(by):
    L = sorted((v["ended"] - v["started"]).total_seconds() / 60 for k, v in lifec.items() if agent.get(k) == a and "ended" in v)
    if L: print(f"  {a}: n={len(L)} median {st.median(L):.0f} p90 {L[int(len(L)*.9)]:.0f} max {L[-1]:.0f}; not ended {sum(1 for k,v in lifec.items() if agent.get(k)==a and 'ended' not in v)}")
# pods at once
edges = []
for k, v in S.items():
    for a_, b_ in v.get("pods", []):
        if a_ >= since: edges.append((a_, 1, agent.get(k, "?"))); edges.append((b_ or max(e[1] for e in ev), -1, agent.get(k, "?")))
edges.sort(key=lambda e: (e[0], e[1]))
cur = collections.Counter(); peak = collections.Counter(); peak_t = {}; allp = 0; allpeak = (0, None)
dur = collections.Counter(); last = None
for t, x, a in edges:
    if last is not None:
        dur[sum(cur.values())] += (t - last).total_seconds()
    cur[a] += x; last = t
    if cur[a] > peak[a]: peak[a] = cur[a]; peak_t[a] = t
    if sum(cur.values()) > allpeak[0]: allpeak = (sum(cur.values()), t)
print("\nsession pods at once: peak by agent", dict(peak), {a: str(t) for a, t in peak_t.items()}, "all", allpeak[0], allpeak[1])
tt = sum(dur.values())
print("  share of time with N session pods:", {n_: f"{100*s/tt:.0f}%" for n_, s in sorted(dur.items())})
# pod time per session
print("\npod minutes per session (all its pods):")
for a in sorted(by):
    L = sorted(sum(((b_ or a_) - a_).total_seconds() for a_, b_ in v.get("pods", [])) / 60 for k, v in lifec.items() if agent.get(k) == a and v.get("pods"))
    if L: print(f"  {a}: n={len(L)} median {st.median(L):.0f} p90 {L[int(len(L)*.9)]:.0f} max {L[-1]:.0f} sum {sum(L)/60:.0f} h")
# copies
print("\ncold copies kept (bytes, files, seconds from the copy's start to cold):")
rows = []
for k, v in S.items():
    if "cold" in v and v.get("copying"):
        t, b, f = v["cold"]; c0 = max(c for c in v["copying"] if c <= t)
        rows.append((b or 0, f or 0, (t - c0).total_seconds(), agent.get(k, "?"), t, k[:8], len(v["copying"]), (c0 - v["ended"]).total_seconds() / 60 if "ended" in v and v["ended"] < c0 else None))
rows.sort()
for r in rows: print(f"  {r[3]:9} {r[5]} {r[0]/2**20:9.1f} MiB {r[1]:7d} files {r[2]:6.0f} s  tries {r[6]}  cold at {r[4]:%m-%d %H:%M}" + (f"  {r[7]:.0f} min after its end" if r[7] is not None else ""))
print("  count", len(rows), "by agent", dict(collections.Counter(r[3] for r in rows)))
print("\ncopies that failed:")
fails = collections.Counter()
for k, v in S.items():
    for t, e in v.get("failed", []):
        key = "read-back cut at the deadline" if "nine tenths" in e else "not a whole tar" if "whole tar" in e else "more than one snapshot" if "more than one" in e else "pod gone" if "pod is gone" in e else e[40:140]
        fails[(agent.get(k, "?"), key)] += 1
for (a, e), c in fails.most_common(): print(f"  {c:3d} {a:9} {e}")
print("\nvolumes: made", sum(1 for v in lifec.values()), "deleted after a copy", sum(1 for v in lifec.values() if "deleted" in v), "still there or unknown", sum(1 for v in lifec.values() if "deleted" not in v))
