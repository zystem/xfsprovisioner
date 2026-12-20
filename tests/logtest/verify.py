"""Compares the log files on the volumes of this node with what VictoriaLogs holds.

Run in the verifier pod of a node:  python verify.py --vl URL --root /scratch --node NAME
Prints one JSON object: for every (gen, inst) the sequence numbers found on the disk (count, min, max,
gaps) and the numbers VictoriaLogs has (count, unique, min, max), and the verdict:
  ok        every number on the disk is in VictoriaLogs
  lost      some numbers on the disk are not in VictoriaLogs (and how many)
  extra     VictoriaLogs has numbers that are not on the disk (should not happen)
  window    lines missing from VictoriaLogs whose time is inside a --window START,END (epoch seconds)
            are counted as "window_lost" and not as lost. A window is for a kill -9 of VictoriaLogs, which
            drops what it acknowledged in the last seconds (its in-memory parts are flushed every few
            seconds); the count is printed, so the size of the exception is visible.
The check "every number on the disk is in VictoriaLogs" is exact: the disk side is read as a set and
the VictoriaLogs side is asked for the unique numbers in ranges of 1000 when the counts differ.
"""
import argparse
import glob
import json
import os
import urllib.parse
import urllib.request
from datetime import datetime, timezone

times = {}


def epoch(ts):
    return datetime.strptime(ts, "%Y-%m-%dT%H:%M:%S.%fZ").replace(tzinfo=timezone.utc).timestamp()


def disk(root):
    found = {}
    times.clear()
    for path in sorted(glob.glob(os.path.join(root, "*", "*.log"))):
        with open(path, "rb") as f:
            for raw in f:
                if not raw.endswith(b"\n"):
                    continue  # a line that is still being written
                try:
                    rec = json.loads(raw)
                    found.setdefault((rec["gen"], rec["inst"]), set()).add(int(rec["seq"]))
                    times[(rec["gen"], rec["inst"], int(rec["seq"]))] = rec["ts"]
                except (ValueError, KeyError):
                    found.setdefault(("bad", "bad"), set()).add(0)
    return found


def vl(url, query):
    body = urllib.parse.urlencode({"query": query}).encode()
    with urllib.request.urlopen(urllib.request.Request(url + "/select/logsql/query", data=body), timeout=60) as r:
        return [json.loads(line) for line in r.read().decode().splitlines() if line]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--vl", required=True)
    ap.add_argument("--root", required=True)
    ap.add_argument("--node", required=True)
    ap.add_argument("--window", action="append", default=[], help="START,END in epoch seconds")
    a = ap.parse_args()
    d = disk(a.root)
    windows = [tuple(float(x) for x in w.split(",")) for w in a.window]

    def in_window(key, seq):
        t = epoch(times[(key[0], key[1], seq)])
        return any(lo <= t <= hi for lo, hi in windows)

    rows = vl(a.vl, f'{{node="{a.node}"}} | stats by (gen, inst) count() n, count_uniq(seq) u, min(seq) lo, max(seq) hi')
    have = {(r["gen"], r["inst"]): r for r in rows}
    out = {}
    for key, seqs in sorted(d.items()):
        r = have.get(key)
        entry = {"disk": len(seqs), "disk_min": min(seqs), "disk_max": max(seqs),
                 "disk_gaps": (max(seqs) - min(seqs) + 1) - len(seqs)}
        if r is None:
            dropped = {s for s in seqs if in_window(key, s)}
            entry.update(vl_unique=0, vl_total=0, missing=len(seqs) - len(dropped), window_lost=len(dropped),
                         verdict="ok" if len(dropped) == len(seqs) else "lost")
        else:
            u = int(r["u"])
            entry.update(vl_unique=u, vl_total=int(r["n"]), vl_max=int(r["hi"]))
            if u == len(seqs) and int(r["hi"]) == max(seqs):
                entry["verdict"] = "ok"
            else:
                # exact: list the unique numbers VictoriaLogs has and subtract
                got = {int(x["seq"]) for x in vl(a.vl, f'{{node="{a.node}",gen="{key[0]}"}} inst:="{key[1]}" | uniq by (seq)')}
                miss = seqs - got
                extra = got - seqs
                dropped = {s for s in miss if in_window(key, s)}
                miss -= dropped
                entry.update(missing=len(miss), extra=len(extra), first_missing=sorted(miss)[:5], window_lost=len(dropped))
                entry["verdict"] = "lost" if miss else ("extra" if extra else "ok")
        out[f"{key[0]}/{key[1]}"] = entry
    for key, r in have.items():
        if key not in d:
            out[f"{key[0]}/{key[1]}"] = {"disk": 0, "vl_unique": int(r["u"]), "vl_total": int(r["n"]), "verdict": "not_on_disk"}
    print(json.dumps({"node": a.node, "series": out}))


if __name__ == "__main__":
    main()
