#!/usr/bin/env python3
"""A soak test with chaos on a real cluster: for hours it creates, moves, cancels, confirms and deletes
volumes in parallel, while it kills the agents and the provisioner at random times, and it checks the
rules that must hold whatever the order of events was.

The programs run as in tools/cluster_e2e.py (from busybox pods, from the binaries of the working tree).
Every volume holds data that the next pod verifies after each move: sha256 of random files, a hard link,
a sparse file, and a log with one numbered line per 0.3 s, so that a line the workload had acknowledged
can never be missing and the numbers have no gap. What is checked, while it runs and at the end:

  1. the data of every volume after every move (see above), a pod that does not start, a move that does
     not end (done or a documented refusal) within the time limit;
  2. no directory of a node that no PV accounts for lives longer than orphanTTL plus a margin, no
     "<dir>.moved" is kept longer than rollbackTTL plus orphanTTL plus a margin, moved-from is dropped
     by the provisioner at rollbackTTL (these are the time rules of SPEC 5.5 and 6.5);
  3. no panic, "DATA RACE" or "fatal error" in the log of any program;
  4. at the end, with the load stopped: no PV of the test's classes, no directory on any node,
     kept_volumes and orphan_dirs are 0, every node is labelled ready, and the descriptors of the agents
     did not grow.

The results: results/cluster_soak.xml (JUnit), results/soak-events.jsonl, results/soak-samples.csv and one
file for each finding in results/findings/.
"""
import argparse
import csv
import datetime
import json
import pathlib
import random
import re
import subprocess
import sys
import tempfile
import threading
import time
import xml.etree.ElementTree as ET

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import cluster_e2e as e  # noqa: E402

GROUP, NS, BASE, CLASS, PINNED = e.GROUP, e.NS, e.BASE, e.CLASS, e.PINNED
ORPHAN_TTL = ROLLBACK_TTL = 600
MARGIN = 360  # the agents look every 5 s and the provisioner re-queues late; this is generous

# The same script for the first and every later pod of a volume: make the data, or verify it, then write
# a numbered line every 0.3 s and say so (ACK n) after the line is on the disk.
WORKLOAD = r"""
cd /d || exit 1
if [ -f MANIFEST ]; then
  if sha256sum -c MANIFEST >/tmp/v 2>&1 && awk 'NR!=$1{exit 1}' log && [ "$(stat -c %h big2)" = 2 ]; then
    echo "VERIFY OK $(wc -l < log)"
  else
    echo "VERIFY FAIL"; cat /tmp/v; wc -l log
  fi
else
  mkdir small; head -c 6000000 /dev/urandom > big1; head -c 2000000 /dev/urandom > big2; ln big2 big2.hard
  dd if=/dev/urandom of=sparse bs=1k count=1 seek=20000 2>/dev/null
  i=0; while [ $i -lt 40 ]; do head -c $((i*997+100)) /dev/urandom > small/f$i; i=$((i+1)); done
  : > log; sha256sum big1 big2 big2.hard sparse small/* > MANIFEST; sync; echo "INIT OK"
fi
n=$(wc -l < log)
trap 'sync; exit 0' TERM
while true; do n=$((n+1)); echo $n >> log; sync; echo "ACK $n"; sleep 0.3 & wait $!; done
"""


class Bad(Exception):
    """A finding: something that must not happen."""


class Soak:
    def __init__(self, k, nodes, tmp, procs, results, hours, workers, seed):
        self.k, self.nodes, self.tmp, self.procs, self.results = k, nodes, tmp, procs, results
        self.load_seconds = hours * 3600  # of load that really ran (see run): not a deadline on the wall clock
        self.ran = 0.0
        self.over = threading.Event()
        self.stop = threading.Event()
        self.obs_stop = threading.Event()
        self.lock = threading.Lock()
        self.counts = {}
        self.findings = []
        self.cases = []  # (name, seconds, error)
        self.workers = workers
        self.seed = seed
        self.ids = 0
        # The orphan clock of an agent and the rollback queue of the provisioner live in memory, so a restart
        # starts them again (SPEC 6.5): the time rules below count from the last start of the program.
        self.not_ready_since, self.not_ready_said = {}, set()
        self.chaos_lock = threading.Lock()  # a program is killed and started again with this held; the observer waits
        self.agent_start = {}
        self.prov_start = 0.0
        (results / "findings").mkdir(parents=True, exist_ok=True)
        self.events = open(results / "soak-events.jsonl", "w")

    # ---- bookkeeping
    def count(self, key, n=1):
        with self.lock:
            self.counts[key] = self.counts.get(key, 0) + n

    def event(self, what, /, **kw):
        with self.lock:
            self.events.write(json.dumps({"t": time.strftime("%H:%M:%S"), "event": what, **kw}) + "\n")
            self.events.flush()

    def next_id(self):
        with self.lock:
            self.ids += 1
            return self.ids

    def finding(self, name, text, diag=""):
        n = len(self.findings) + 1
        with self.lock:
            self.findings.append((name, text))
        (self.results / "findings" / f"{n:03d}-{re.sub('[^a-z0-9]+', '-', name.lower())[:40]}.txt").write_text(f"{name}\n{text}\n\n{diag}\n")
        print(f"FINDING {n}: {name}: {text[:300]}", flush=True)
        self.event("finding", name=name, text=text[:300])

    def diag(self, vol=None):
        out = []
        for what in (["-n", NS, "get", "pods,pvc", "-o", "wide"], ["get", "pv", "-o", "wide"], ["get", "nodes", "-L", f"{GROUP}/ready"]):
            out.append("$ kubectl " + " ".join(what) + "\n" + self.k.kc(*what, check=False).stdout[-2500:])
        if vol:
            for what in (["-n", NS, "get", "pvc", vol, "-o", "yaml"],):
                out.append("$ kubectl " + " ".join(what) + "\n" + self.k.kc(*what, check=False).stdout[-3000:])
        for n in self.nodes + ["provisioner"]:
            f = self.tmp / ("provisioner.log" if n == "provisioner" else f"agent-{n}.log")
            lines = f.read_text(errors="replace").splitlines()
            keep = [x for x in lines if vol and vol in x][-15:] or lines[-10:]
            out.append(f"log of {n}:\n" + "\n".join(keep))
        return "\n".join(out)

    # ---- small operations
    def pvc_ann(self, name, key):
        return (self.k.get("-n", NS, "pvc", name)["metadata"].get("annotations") or {}).get(f"{GROUP}/{key}")

    def pv_of(self, name):
        pv = self.k.get("-n", NS, "pvc", name)["spec"].get("volumeName")
        return self.k.get("pv", pv) if pv else None

    def pv_node(self, name):
        return self.pv_of(name)["metadata"]["annotations"][f"{GROUP}/node"]

    def pod_phase(self, pod):
        return self.k.get("-n", NS, "pod", pod)["status"].get("phase")

    def logs(self, pod):
        return self.k.kc("-n", NS, "logs", pod, check=False).stdout

    def last_ack(self, pod):
        acks = re.findall(r"^ACK (\d+)$", self.logs(pod), re.M)
        return int(acks[-1]) if acks else 0

    def wait(self, what, fn, timeout, every=2.0):
        try:
            return self.k.wait_for(what, fn, timeout=timeout, every=every)
        except AssertionError as ex:
            raise Bad(str(ex)) from None

    def start_pod(self, v, node=None):
        v["pods"] += 1
        pod = f"{v['name']}-p{v['pods']}"
        self.k.apply(e.app_pod(pod, v["name"], ["sh", "-c", WORKLOAD], node=node))
        self.wait(f"{pod} running", lambda: self.pod_phase(pod) == "Running", 300, every=3)
        got = self.wait(f"{pod} verified", lambda: re.search(r"(INIT OK|VERIFY OK (\d+)|VERIFY FAIL)", self.logs(pod)), 90, every=2)
        if got.group(1) == "VERIFY FAIL":
            raise Bad(f"the data of {v['name']} is not whole on node {self.pod_node(pod)}:\n{self.logs(pod)[:1500]}")
        self.wait(f"{pod} acks", lambda: self.last_ack(pod) >= 2, 60)
        n = int(got.group(2)) if got.group(2) else 0
        if n < v["acked"]:
            raise Bad(f"{v['name']}: the workload had acknowledged line {v['acked']} but the log has {n} lines after the move")
        v["pod"] = pod
        self.count("pods verified")
        return pod

    def pod_node(self, pod):
        return self.k.get("-n", NS, "pod", pod)["spec"].get("nodeName")

    def stop_pod(self, v):
        v["acked"] = max(v["acked"], self.last_ack(v["pod"]))
        self.k.kc("-n", NS, "delete", "pod", v["pod"], "--wait=true", "--timeout=120s")
        v["pod"] = None

    def state_wait(self, name, want, timeout, node=None):
        """The move state of a PVC: `want` or a refusal (a string that starts with "failed"). The state of an
        earlier move stays on the PVC, so "done" counts only when the PV is on `node`."""
        def reached():
            st = self.pvc_ann(name, "move-state") or ""
            if st == "done" and node and self.pv_node(name) != node:
                return None
            return st if st == want or st.startswith("failed") else None
        return self.wait(f"move-state {want}", reached, timeout, every=3)

    def clear_move(self, v):
        self.k.kc("-n", NS, "annotate", "pvc", v["name"], f"{GROUP}/move-to-", check=False)
        # "done" of the last move stays on the PVC until the next move starts, so it is not a move that is going on
        self.wait("move cleared", lambda: self.pvc_ann(v["name"], "move-state") in (None, "done") and (self.pv_of(v["name"])["metadata"]["annotations"].get(f"{GROUP}/move-target") is None), 120, every=3)

    # ---- the lifecycles
    def move_volume(self, w, rnd):
        name = f"sk{w}-{self.next_id()}"
        v = {"name": name, "pods": 0, "pod": None, "acked": 0, "gone": False}
        self.event("volume", name=name, type="pinned")
        try:
            self.k.apply({"apiVersion": "v1", "kind": "PersistentVolumeClaim",
                          "metadata": {"name": name, "namespace": NS, "annotations": {f"{GROUP}/size": "64Mi"}},
                          "spec": {"accessModes": ["ReadWriteOncePod"], "storageClassName": PINNED, "resources": {"requests": {"storage": "1Gi"}}}})
            self.start_pod(v, node=rnd.choice(self.nodes))
            for _ in range(rnd.randint(1, 4)):
                if self.stop.is_set() or v["gone"]:
                    break
                self.hop(v, rnd)
            self.count("volumes finished")
        except Exception as ex:  # a finding: keep what the cluster looked like
            self.finding(f"volume {name}", f"{type(ex).__name__}: {ex}", self.diag(name))
        finally:
            self.remove(v)

    def hop(self, v, rnd):
        name = v["name"]
        cur = self.pv_node(name)
        target = rnd.choice([n for n in self.nodes if n != cur])
        mode = rnd.choices(["normal", "cancel", "early", "abort"], [58, 17, 15, 10])[0]
        self.count(f"hop {mode}")
        self.event("hop", volume=name, mode=mode, src=cur, dst=target)
        acked = self.last_ack(v["pod"])
        v["acked"] = max(v["acked"], acked)
        self.k.kc("-n", NS, "annotate", "pvc", name, f"{GROUP}/move-to={target}", "--overwrite")
        if mode == "cancel":
            time.sleep(rnd.uniform(0, 30))
            self.clear_move(v)
            if self.pv_node(name) != cur:
                raise Bad(f"{name}: a cancelled move switched the PV to {self.pv_node(name)}")
            return
        if mode == "abort":
            time.sleep(rnd.uniform(0, 20))
            self.remove(v)  # the PVC goes in the middle of a move
            v["gone"] = True
            return
        if mode == "early":
            self.stop_pod(v)  # the workload stops before the passes are done
        else:
            st = self.state_wait(name, "ready-to-stop", 300)
            if st.startswith("failed"):
                return self.refused(v, st)
            self.stop_pod(v)
        st = self.state_wait(name, "done", 360, node=target)
        if st.startswith("failed"):
            self.refused(v, st)
            if v["pod"] is None:
                self.start_pod(v)
            return
        self.count("moves done")
        if rnd.random() < 0.5:
            self.k.kc("-n", NS, "annotate", "pvc", name, f"{GROUP}/move-confirm=true", "--overwrite", check=False)
        got = self.pv_node(name)
        if got != target:
            raise Bad(f"{name}: the move is done but the PV is on {got}, not on {target}")
        self.start_pod(v)

    def refused(self, v, state):
        """A move that failed before the switch: allowed only for a reason of the documented kind."""
        self.count("moves refused")
        self.event("refused", volume=v["name"], state=state)
        if not re.search(r"rollback copy|exists on node|not enough free space|busy|is not ready for volumes", state):
            raise Bad(f"{v['name']}: the move failed for a reason that is not documented: {state}")
        self.clear_move(v)

    def remove(self, v):
        for pod in [f"{v['name']}-p{i}" for i in range(1, v["pods"] + 1)]:
            self.k.kc("-n", NS, "delete", "pod", pod, "--wait=true", "--timeout=120s", "--ignore-not-found", check=False)
        self.k.kc("-n", NS, "delete", "pvc", v["name"], "--wait=true", "--timeout=120s", "--ignore-not-found", check=False)

    def floating_volume(self, w, rnd):
        name = f"sf{w}-{self.next_id()}"
        v = {"name": name, "pods": 0, "pod": None, "acked": 0, "gone": False}
        self.event("volume", name=name, type="floating")
        try:
            self.k.apply({"apiVersion": "v1", "kind": "PersistentVolumeClaim",
                          "metadata": {"name": name, "namespace": NS, "annotations": {f"{GROUP}/size": "32Mi"}},
                          "spec": {"accessModes": ["ReadWriteOncePod"], "storageClassName": CLASS, "resources": {"requests": {"storage": "1Gi"}}}})
            self.wait("bound", lambda: self.k.get("-n", NS, "pvc", name)["status"].get("phase") == "Bound", 120)
            self.start_pod(v)
            time.sleep(rnd.uniform(1, 20))
            self.count("volumes finished")
        except Exception as ex:
            self.finding(f"volume {name}", f"{type(ex).__name__}: {ex}", self.diag(name))
        finally:
            self.remove(v)

    def worker(self, w):
        rnd = random.Random(self.seed * 100 + w)
        while not self.stop.is_set() and not self.over.is_set():
            try:
                (self.floating_volume if w == 0 else self.move_volume)(w, rnd)
            except Exception as ex:  # the cluster itself is not answering: say so and go on
                self.finding(f"worker {w}", f"{type(ex).__name__}: {ex}")
                time.sleep(20)

    # ---- chaos
    def chaos(self):
        rnd = random.Random(self.seed)
        while not self.stop.wait(rnd.uniform(60, 240)):
            what = rnd.choices(["agent", "provisioner", "both"], [60, 28, 12])[0]
            node = rnd.choice(self.nodes)
            self.count(f"kill {what}")
            self.event("kill", what=what, node=node)
            try:
                self.chaos_lock.acquire()
                if what in ("agent", "both"):
                    e.kill_agent(self.k, node, self.procs)
                    e.start_agent(self.k, node, self.tmp, self.procs)
                    self.agent_start[node] = time.time()
                if what in ("provisioner", "both"):
                    e.kill_provisioner(self.k, self.procs)
                    e.start_provisioner(self.k, self.tmp, self.procs, append=True)
                    self.prov_start = time.time()
            except Exception as ex:
                self.finding("chaos", f"{what} on {node}: {ex}")
            finally:
                if self.chaos_lock.locked():
                    self.chaos_lock.release()

    # ---- the observer
    def proc_stat(self, pod, prog):
        pids = self.k.kc("-n", NS, "exec", pod, "--", "pidof", prog, check=False).stdout.split()
        if not pids:
            return None
        pid = pids[0]
        st = self.k.kc("-n", NS, "exec", pod, "--", "cat", f"/proc/{pid}/status", check=False).stdout
        fds = self.k.kc("-n", NS, "exec", pod, "--", "ls", f"/proc/{pid}/fd", check=False).stdout.split()
        rss = re.search(r"VmRSS:\s+(\d+) kB", st)
        thr = re.search(r"Threads:\s+(\d+)", st)
        return {"rss_kb": int(rss.group(1)) if rss else 0, "threads": int(thr.group(1)) if thr else 0, "fds": len(fds)}

    def scan_logs(self):
        for n in self.nodes + ["provisioner"]:
            f = self.tmp / ("provisioner.log" if n == "provisioner" else f"agent-{n}.log")
            for i, line in enumerate(f.read_text(errors="replace").splitlines()):
                if re.search(r"panic:|DATA RACE|fatal error:|goroutine \d+ \[", line) and (n, i) not in self.seen_bad:
                    self.seen_bad.add((n, i))
                    self.finding(f"{n} crashed", line[:300], "\n".join(f.read_text(errors="replace").splitlines()[max(0, i - 5):i + 25]))

    def observer(self):
        self.first_seen = {}
        self.seen_bad = set()
        self.samples = csv.writer(open(self.results / "soak-samples.csv", "w"))
        self.samples.writerow(["time", "who", "rss_kb", "threads", "fds", "kept_volumes", "orphan_dirs", "pvs", "dirs"])
        while not self.obs_stop.wait(60):
            try:
                self.observe_once()
            except Exception as ex:
                print(f"observer: {ex}", flush=True)

    def programs_alive(self):
        """A program that is not running although the test did not kill it is a finding (it crashed or its pod ended). It is started
        again, so that the run goes on and shows what else happens."""
        gone = lambda pod, prog: self.proc_stat(pod, prog) is None and (time.sleep(15) or self.proc_stat(pod, prog) is None)  # a started program takes a moment to appear
        with self.chaos_lock:
            for n in self.nodes:
                if gone(f"agent-{n}", "agent"):
                    self.finding("an agent is not running", f"no agent process in the pod of {n} that the test did not kill", self.diag())
                    e.start_agent(self.k, n, self.tmp, self.procs)
                    self.agent_start[n] = time.time()
            if gone("provisioner", "provisioner"):
                self.finding("the provisioner is not running", "no provisioner process in its pod that the test did not kill", self.diag())
                e.start_provisioner(self.k, self.tmp, self.procs, append=True)
                self.prov_start = time.time()

    def ready_watch(self, now):
        """A node whose label is not `ready` for more than 5 minutes is a finding (an agent that is killed is back in seconds)."""
        ready = set(e.ready_nodes(self.k))
        for n in self.nodes:
            if n in ready:
                self.not_ready_since.pop(n, None)
                self.not_ready_said.discard(n)
                continue
            t0 = self.not_ready_since.setdefault(n, now)
            if now - t0 > 300 and n not in self.not_ready_said:
                self.not_ready_said.add(n)
                self.finding("a node stays not ready", f"{n} has not had the label ready=true for {now - t0:.0f} s", self.diag())

    def observe_once(self):
        self.ready_watch(time.time())
        self.programs_alive()
        pvs = [p for p in self.k.get("pv")["items"] if p["spec"].get("storageClassName") in (CLASS, PINNED)]
        dirs = {n: self.k.kc("-n", NS, "exec", f"agent-{n}", "--", "ls", BASE, check=False).stdout.split() for n in self.nodes}
        now = time.time()
        for n in self.nodes:
            m = e.metrics_of(self.k, n) if self.k.kc("-n", NS, "get", "pod", f"agent-{n}", check=False).returncode == 0 else ""
            ps = self.proc_stat(f"agent-{n}", "agent") or {"rss_kb": 0, "threads": 0, "fds": 0}
            self.samples.writerow([time.strftime("%H:%M:%S"), n, ps["rss_kb"], ps["threads"], ps["fds"],
                                   e.metric(m, "xfsprovisioner_kept_volumes"), e.metric(m, "xfsprovisioner_orphan_dirs"), len(pvs), len(dirs[n])])
            self.last_stat[n] = ps
            self.first_stat.setdefault(n, ps)
        # Which directory does some PV account for?
        owned = set()
        for p in pvs:
            a = p["metadata"].get("annotations", {})
            base = p["spec"]["local"]["path"].rsplit("/", 1)[1]
            for n in ([a[f"{GROUP}/node"]] if f"{GROUP}/node" in a else self.nodes):
                owned.add((n, base))
            owned.add((a.get(f"{GROUP}/move-target"), base))  # the incoming directory
            mf = a.get(f"{GROUP}/moved-from")
            if mf:
                owned.add((mf.split(":")[0], base + ".moved"))
        seen = set()
        for n, names in dirs.items():
            for d in names:
                key = (n, d)
                seen.add(key)
                if key in owned:
                    self.first_seen.pop(key, None)
                    continue
                t0 = max(self.first_seen.setdefault(key, now), self.agent_start.get(n, 0))
                limit = ORPHAN_TTL + MARGIN
                if now - t0 > limit and key not in self.reported:
                    self.reported.add(key)
                    self.finding("a directory that no PV accounts for is not removed",
                                 f"{d} on {n}: {now - t0:.0f} s after it was first seen without a PV (orphanTTL {ORPHAN_TTL} s)", self.diag())
        for key in list(self.first_seen):
            if key not in seen:
                self.first_seen.pop(key)
        for p in pvs:
            a = p["metadata"].get("annotations", {})
            at, mf = a.get(f"{GROUP}/moved-at"), a.get(f"{GROUP}/moved-from")
            if at and mf:
                age = now - datetime.datetime.fromisoformat(at.replace("Z", "+00:00")).timestamp()
                age = min(age, now - self.prov_start + ROLLBACK_TTL) if self.prov_start else age
                if age > ROLLBACK_TTL + MARGIN and p["metadata"]["name"] not in self.reported:
                    self.reported.add(p["metadata"]["name"])
                    self.finding("moved-from is not dropped at rollbackTTL", f"{p['metadata']['name']}: {age:.0f} s after the move (rollbackTTL {ROLLBACK_TTL} s)", self.diag())
        self.scan_logs()

    # ---- the end
    def finish(self):
        """The load is stopped. What must be true after the TTLs."""
        self.stop.set()
        for t in self.threads:
            t.join(timeout=900)
        for n in self.nodes:
            if self.k.kc("-n", NS, "exec", f"agent-{n}", "--", "pidof", "agent", check=False).stdout.strip() == "":
                e.start_agent(self.k, n, self.tmp, self.procs)
        if self.k.kc("-n", NS, "exec", "provisioner", "--", "pidof", "provisioner", check=False).stdout.strip() == "":
            e.start_provisioner(self.k, self.tmp, self.procs, append=True)
        # The pods of the workload only: the pods that run the programs stay.
        left = [x["metadata"]["name"] for x in self.k.get("-n", NS, "pods")["items"] if re.match(r"s[kf]\d+-", x["metadata"]["name"])]
        if left:
            self.k.kc("-n", NS, "delete", "pod", *left, "--wait=true", "--timeout=300s", check=False)
        self.k.kc("-n", NS, "delete", "pvc", "--all", "--wait=true", "--timeout=300s", check=False)

        def case(name, fn):
            t0 = time.time()
            try:
                fn()
                self.cases.append((name, time.time() - t0, None))
            except Exception as ex:
                self.cases.append((name, time.time() - t0, f"{type(ex).__name__}: {ex}"))
                print(f"FAIL {name}: {ex}", flush=True)

        def pvs_gone():
            self.wait("PVs gone", lambda: not [p for p in self.k.get("pv")["items"] if p["spec"].get("storageClassName") in (CLASS, PINNED)], 300, every=5)
        case("no PV of the test's classes is left", pvs_gone)

        def dirs_gone():
            def empty():
                return all(not self.k.kc("-n", NS, "exec", f"agent-{n}", "--", "ls", BASE, check=False).stdout.split() for n in self.nodes) or None
            self.wait("directories gone", empty, ORPHAN_TTL + ROLLBACK_TTL + MARGIN + 120, every=15)
        case("no directory is left on any node (after rollbackTTL and orphanTTL)", dirs_gone)

        def metrics_zero():
            for n in self.nodes:
                m = e.metrics_of(self.k, n)
                for name in ("xfsprovisioner_kept_volumes", "xfsprovisioner_orphan_dirs"):
                    v = e.metric(m, name)
                    assert v == 0.0, f"{name} on {n} is {v}"
        case("kept_volumes and orphan_dirs are 0", metrics_zero)
        case("every node is labelled ready", lambda: self.wait("ready", lambda: e.ready_nodes(self.k) == sorted(self.nodes), 120))

        def no_growth():
            for n in self.nodes:
                a, b = self.first_stat.get(n), self.last_stat.get(n)
                if a and b and b["fds"] > a["fds"] + 50:
                    raise Bad(f"the agent on {n} holds {b['fds']} descriptors, it held {a['fds']} at the start")
        case("the descriptors of the agents did not grow", no_growth)
        self.scan_logs()
        self.obs_stop.set()

    def run(self):
        self.reported = set()
        self.first_stat, self.last_stat = {}, {}
        self.threads = [threading.Thread(target=self.worker, args=(w,), daemon=True) for w in range(self.workers)]
        self.threads += [threading.Thread(target=self.chaos, daemon=True), threading.Thread(target=self.observer, daemon=True)]
        for t in self.threads:
            t.start()
        # The load runs for `load_seconds` of time that this program really ran. A tick that took far longer than
        # it should (the machine slept, the process was frozen) is not counted and is a finding: an 8 hour run
        # must not be 40 minutes of work and a wall clock that says 8 hours.
        last_tick, last_wall, last_say = time.monotonic(), time.time(), 0.0
        while self.ran < self.load_seconds and not self.stop.is_set():
            time.sleep(5)
            now, wall = time.monotonic(), time.time()
            dt, last_tick = now - last_tick, now
            gap, last_wall = wall - last_wall, wall  # the monotonic clock stops while the machine sleeps, the wall clock does not
            if gap > 60:
                self.finding("the run was frozen", f"one tick of 5 s took {gap:.0f} s by the wall clock (the machine or the pod was stopped); that time is not counted as load")
            elif dt <= 60:
                self.ran += dt
            if now - last_say > 600:
                last_say = now
                print(f"[{time.strftime('%H:%M:%S')}] ran {self.ran / 3600:.2f} of {self.load_seconds / 3600:.2f} h; {int((self.load_seconds - self.ran) / 60)} min left; findings {len(self.findings)}; {json.dumps(self.counts, sort_keys=True)}", flush=True)
        self.over.set()
        self.stop.set()
        self.finish()

    def write(self):
        suite = ET.Element("testsuite", name="cluster_soak")
        cases = list(self.cases)
        cases.append(("no finding during the run", 0.0, "\n".join(f"{n}: {t[:200]}" for n, t in self.findings) or None))
        props = ET.SubElement(suite, "properties")
        for key, val in (("load_hours_wanted", f"{self.load_seconds / 3600:.2f}"), ("load_hours_ran", f"{self.ran / 3600:.2f}"), ("seed", str(self.seed)), ("counts", json.dumps(self.counts, sort_keys=True))):
            ET.SubElement(props, "property", name=key, value=val)
        suite.set("tests", str(len(cases)))
        suite.set("failures", str(sum(1 for c in cases if c[2])))
        for n, d, err in cases:
            tc = ET.SubElement(suite, "testcase", classname="cluster_soak", name=n, time=f"{d:.1f}")
            if err:
                ET.SubElement(tc, "failure", message=err[:200]).text = err
        root = ET.Element("testsuites")
        root.append(suite)
        ET.ElementTree(root).write(self.results / "cluster_soak.xml", encoding="utf-8", xml_declaration=True)
        return any(c[2] for c in cases)


INSTALLED_DS = ("xfsprovisioner", "xfsprovisioner-agent")


def installed_agents(k, pause):
    """Pause or restore the installed agents of the chart (they share the XFS, the node label and the probe
    project number with the agents of the test). Paused by a node selector that no node has; the provisioner
    of the chart stays. Does nothing where the DaemonSet is not there."""
    ns, name = INSTALLED_DS
    # --ignore-not-found: an absent DaemonSet is an empty answer; any other failure (no API) raises, it is not "nothing to do"
    if not k.kc("-n", ns, "get", "ds", name, "--ignore-not-found", "-o", "name").stdout.strip():
        print(f"no DaemonSet {ns}/{name}: nothing to {'pause' if pause else 'restore'}", flush=True)
        return
    selector = {"xfsp-paused-for-soak": "true"} if pause else None
    k.kc("-n", ns, "patch", "ds", name, "--type", "merge", "-p", json.dumps({"spec": {"template": {"spec": {"nodeSelector": selector}}}}))
    if pause:
        k.wait_for("installed agents stopped", lambda: k.get("-n", ns, "ds", name)["status"].get("numberReady", 0) == 0, timeout=180, every=3)
    else:
        k.kc("-n", ns, "rollout", "status", f"ds/{name}", "--timeout=300s")
    print(f"installed agents {'paused' if pause else 'restored'}", flush=True)


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--context", required=True, help='kube context; "" is the cluster this program runs in (a worker pod with a ServiceAccount)')
    ap.add_argument("--workers", required=True, help="comma separated node names, each with the logs volume")
    ap.add_argument("--hours", type=float, default=8.0, help="how long the load runs (the end checks take up to 25 minutes more)")
    ap.add_argument("--volumes", type=int, default=5, help="volumes that are moved at the same time (one more floating-volume worker runs besides)")
    ap.add_argument("--rsync-binary", help="a static rsync to use instead of the one of the agent image (no docker then)")
    ap.add_argument("--pause-installed", action="store_true", help="pause the installed agents of the chart for the run and restore them at its end, whatever its end")
    ap.add_argument("--restore-installed-only", action="store_true", help="only restore the installed agents (the step that runs after a run that was cut) and exit")
    ap.add_argument("--seed", type=int, default=int(time.time()) % 100000)
    ap.add_argument("--results", default=str(e.ROOT / "results"))
    a = ap.parse_args()
    nodes = a.workers.split(",")
    k = e.Cluster(a.context)
    if a.restore_installed_only:
        installed_agents(k, pause=False)
        return
    results = pathlib.Path(a.results)
    results.mkdir(parents=True, exist_ok=True)
    procs = []
    print(f"seed {a.seed}, {a.hours} h, {a.volumes} moving volumes", flush=True)
    with tempfile.TemporaryDirectory() as tmp:
        tmp = pathlib.Path(tmp)
        e.build(tmp, rsync=a.rsync_binary)
        soak = None
        try:
            if a.pause_installed:
                installed_agents(k, pause=True)
            e.setup(k, nodes, tmp, procs, None)
            k.wait_for("every node ready=true", lambda: e.ready_nodes(k) == sorted(nodes), timeout=120)
            soak = Soak(k, nodes, tmp, procs, results, a.hours, a.volumes + 1, a.seed)
            soak.run()
        finally:
            if soak:
                soak.stop.set()
                for f in tmp.glob("*.log"):
                    (results / f"soak-{f.name}").write_bytes(f.read_bytes())
            e.teardown(k, nodes, procs)
            if a.pause_installed:
                installed_agents(k, pause=False)
    failed = soak.write() if soak else True
    if soak:
        print(f"SOAK RESULT: {'FAILED' if failed else 'passed'}; load {soak.ran / 3600:.2f} of {soak.load_seconds / 3600:.2f} h; findings {len(soak.findings)}; {json.dumps(soak.counts, sort_keys=True)}")
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
