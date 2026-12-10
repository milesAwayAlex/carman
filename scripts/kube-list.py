"""kubectl's JSON output on stdin, as one List on stdout.

What `kubectl ... -o json` prints for several objects depends on its
version: older ones print one List, newer ones (1.33 and 1.37 were seen
to) print the objects one after another. This reads either, or a mix (a single
object, Lists among objects), and prints one List of all the objects in
the order they came, a List's items in its place. Run it with python3 -I.
"""
import json
import sys


def objects(text):
    dec, at, out = json.JSONDecoder(), 0, []
    while True:
        while at < len(text) and text[at].isspace():
            at += 1
        if at >= len(text):
            return out
        obj, at = dec.raw_decode(text, at)
        if isinstance(obj, dict) and obj.get("kind", "").endswith("List") and "items" in obj:
            out.extend(obj["items"] or [])
        else:
            out.append(obj)


json.dump({"apiVersion": "v1", "kind": "List", "items": objects(sys.stdin.read())}, sys.stdout)
sys.stdout.write("\n")
