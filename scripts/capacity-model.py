#!/usr/bin/env python3
# The capacity model of docs/capacity.md as arithmetic, so that it can be
# rerun with other measurements: capacity-model.py [NAME=VALUE ...].
# Sizes are GiB, times hours unless a name says otherwise.
import sys
P = dict(
    # The node (df, /proc, the kubelet's thresholds).
    disk=188.7, inodes=12.58e6, memory=19.5, cpu=8.0, root_disk=58.7,
    evict_share=0.05,            # the kubelet's hard eviction, of each filesystem
    # What is on the state disk whether or not sessions run.
    fixed=100.0, fixed_inodes=4.2e6,
    line=25.0,                   # dispatcher.disk.below[0] and admitBelow
    # The lead (per-session volume, a checkout and an install).
    lead_gib=3.6, lead_inodes=375e3, lead_mean_gib=2.0,
    lead_run=1.44, lead_pod=0.83,
    # The lead on a shared work tree.
    tree_fixed=5.6, tree_gib=0.88, tree_inodes=186e3,
    # The director's children and the rest.
    small_gib=0.02, small_rate=4.3, small_run=0.41,
    hold=65 / 60,                # sessions.bindingLapse, the hot hold
    # One cold copy, in seconds, by how it is read back.
    copy_dump=3600.0,            # never done: cut at the deadline
    copy_restore=240.0, copy_restore_nodeps=60.0, copy_small=30.0,
    tier_jobs=1,
    # Rates seen, lead sessions an hour.
    rate_day=1.3, rate_mean=1.8, rate_busy=6.0, rate_peak=10.0,
    max_live=5,
)
for a in sys.argv[1:]:
    k, v = a.split("=", 1)
    P[k] = float(v)
p = type("P", (), P)
room = p.disk - p.fixed - p.line
room_inodes = p.inodes - p.fixed_inodes - p.inodes * p.line / p.disk
print(f"room for sessions on the state disk: {room:.0f} GiB, {room_inodes / 1e6:.1f} M inodes "
      f"(eviction at {p.disk * p.evict_share:.1f} GiB free)")

def stay(copy_s, wait=0.0):  # how long a lead volume is on the node
    return p.lead_run + p.hold + wait + copy_s / 3600

print("\nper-session volumes, by lead sessions an hour:")
print(f"  {'':34}{'day':>8}{'mean':>8}{'busy 4h':>8}{'peak h':>8}   most that holds")
for name, c in (("read-back by restore", p.copy_restore), ("restore, no dependency dirs", p.copy_restore_nodeps)):
    s = stay(c)
    lane = p.tier_jobs * 3600 / c
    row = [f"  {name + ', lane use':34}"] + [f"{r * c / 3600 / p.tier_jobs + p.small_rate * p.copy_small / 3600 / p.tier_jobs:8.2f}" for r in (p.rate_day, p.rate_mean, p.rate_busy, p.rate_peak)]
    print("".join(row) + f"   {lane:.0f}/h")
    row = [f"  {name + ', GiB held':34}"] + [f"{r * p.lead_gib * s:8.0f}" for r in (p.rate_day, p.rate_mean, p.rate_busy, p.rate_peak)]
    print("".join(row) + f"   {room / (p.lead_gib * s):.1f}/h ({room / (p.lead_mean_gib * s):.1f}/h at {p.lead_mean_gib} GiB)")
    row = [f"  {name + ', M inodes held':34}"] + [f"{r * p.lead_inodes * s / 1e6:8.1f}" for r in (p.rate_day, p.rate_mean, p.rate_busy, p.rate_peak)]
    print("".join(row) + f"   {room_inodes / (p.lead_inodes * s):.1f}/h")
print(f"  with the dump read-back a full volume never leaves: the disk lasts {room / (p.rate_day * p.lead_gib):.0f} h at the day's rate, "
      f"{room / (p.rate_mean * p.lead_gib):.0f} h at the mean, {room / (p.rate_busy * p.lead_gib):.1f} h at the busy rate")
small = p.small_rate * p.small_gib * (p.small_run + p.hold + p.copy_small / 3600)
print(f"  the director's children and the rest hold {small:.2f} GiB")

print("\na shared work tree for the lead:")
s = p.lead_run + p.hold
for name, t, i in (("tree kept through the hot hold", s, s), ("node_modules removed with the pod", s, p.lead_pod)):
    held = [p.tree_fixed + r * p.tree_gib * t for r in (p.rate_day, p.rate_mean, p.rate_busy, p.rate_peak)]
    ino = [r * p.tree_inodes * i / 1e6 for r in (p.rate_day, p.rate_mean, p.rate_busy, p.rate_peak)]
    print(f"  {name + ', GiB held':40}" + "".join(f"{h:8.0f}" for h in held) + f"   {(room - p.tree_fixed) / (p.tree_gib * t):.0f}/h")
    print(f"  {name + ', M inodes held':40}" + "".join(f"{x:8.1f}" for x in ino) + f"   {room_inodes / (p.tree_inodes * i):.0f}/h")
print(f"  with the store away: {room / (p.rate_busy * p.small_gib):.0f} h of the busy rate fit (transcripts only)")

print(f"\npods: the pool admits {p.max_live / p.lead_pod:.1f} lead sessions an hour at their mean pod time ({p.lead_pod} h)")
print(f"five leads at once: {5 * p.lead_gib:.0f} GiB and {5 * p.lead_inodes / 1e6:.1f} M inodes in four minutes; "
      f"{5 * p.copy_restore / 60 / p.tier_jobs:.0f} min of the lane; 10 of {p.cpu:.0f} cores at their limits")
print(f"the line that lets five running leads finish above eviction: {p.disk * p.evict_share + p.max_live * p.lead_gib:.0f} GiB "
      f"(shared tree: {p.disk * p.evict_share + p.max_live * p.tree_gib:.0f})")
