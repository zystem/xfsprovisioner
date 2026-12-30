#!/usr/bin/env python3
"""End-to-end test of the provisioner and the agents on a real cluster.

Runs the two programs from privileged busybox pods (their binaries are copied
in with kubectl cp, so no image or registry is needed), on the XFS user volume
`logs` of each worker. Everything it makes is removed at the end, also after a
failure. Results are written as JUnit XML.

    tools/cluster_e2e.py --context admin@home --workers talos-worker-1,talos-worker-2,talos-worker-3
"""
import argparse
import datetime
import json
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile
import time
import xml.etree.ElementTree as ET

ROOT = pathlib.Path(__file__).resolve().parent.parent
NS = "xfsp-e2e"
CLASS = "xfsp-e2e"
PINNED = "xfsp-e2e-pinned"
GROUP = "xfsprovisioner.example"
BASE = "/var/mnt/logs/e2e"
# A pass of the 300 MB file lasts about 15 s, so that a kill can be put into the middle of the file (the agent
# wants the same parameters in every class it serves).
MOVE_BANDWIDTH = "20Mi"
BIG = 300_000_000
QUOTA = 400 * 1024 * 1024  # the size annotation of the volumes of the restart cases
MOUNT = "/var/mnt/logs"
MIB = 1 << 20
DOOR_PORT = 18443
AUDIENCE = "xfsprovisioner-move"


def run(cmd, **kw):
    """Run a program with an argument list, never through a shell."""
    return subprocess.run(cmd, check=False, text=True, **kw)


def node_report(k, nodes):
    """What the nodes looked like when a case failed, for a failure that the agent log does not explain (a write that
    gave ENOSPC with space left, a pod that did not go away): the free space of the volume and what each directory
    of the test holds (from the test agent pod of the node), the conditions that are not Ready (DiskPressure), the pods
    that have a deletion time, and the events of the namespace."""
    out = []
    for n in nodes:
        for what in (["df", "-k", "/var/mnt/logs"], ["du", "-k", "-d", "1", BASE]):
            r = k.kc("-n", NS, "exec", f"agent-{n}", "--", *what, check=False)
            out.append(f"$ on {n}: {' '.join(what)}\n{(r.stdout or r.stderr)[-1500:]}")
        try:
            bad = [f"{c['type']}={c['status']} ({c.get('reason', '')})" for c in k.get("node", n)["status"]["conditions"]
                   if (c["type"] == "Ready") != (c["status"] == "True")]
        except (RuntimeError, KeyError, ValueError) as e:
            bad = [f"not read: {e}"]
        out.append(f"conditions of {n} that are not good: {bad or 'none'}")
    try:
        gone = [p["metadata"]["name"] for p in k.get("pods", "-n", NS)["items"] if p["metadata"].get("deletionTimestamp")]
    except (RuntimeError, ValueError) as e:
        gone = [f"not read: {e}"]
    out.append(f"pods with a deletion time: {gone or 'none'}")
    out.append("$ kubectl -n " + NS + " get events\n" + k.kc("-n", NS, "get", "events", "--sort-by=.lastTimestamp", check=False).stdout[-2500:])
    return out


class Cluster:
    def __init__(self, ctx):
        # An empty context is the cluster the program runs in (a Buildbot worker with a ServiceAccount).
        self.ctx = ctx
        self.base = ["kubectl"] + (["--context", ctx] if ctx else [])

    def kc(self, *args, input=None, check=True):
        r = run([*self.base, *args], input=input, capture_output=True)
        if check and r.returncode != 0:
            raise RuntimeError(f"kubectl {' '.join(args)}: {r.stderr.strip() or r.stdout.strip()}")
        return r

    def apply(self, *objs):
        for o in objs:
            self.kc("apply", "-f", "-", input=json.dumps(o))

    def get(self, *args):
        return json.loads(self.kc("get", *args, "-o", "json").stdout)

    def wait_for(self, what, fn, timeout=90, every=1.0):
        end = time.time() + timeout
        last = None
        while time.time() < end:
            try:
                last = fn()
                if last:
                    return last
            except Exception as e:  # keep trying until the time is up
                last = e
            time.sleep(every)
        raise AssertionError(f"timeout waiting for {what} (last: {last})")


def build(outdir, rsync=None):
    """The binaries of the working tree. The static rsync is the one of the agent image, made by docker; where
    there is no docker (a worker pod) `rsync` is the path of a static rsync that is already there."""
    env = {**os.environ, "CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": "amd64", "GOFLAGS": "-mod=mod"}
    for name in ("agent", "provisioner"):
        r = run(["go", "build", "-buildvcs=false", "-o", str(outdir / name), f"./cmd/{name}"],
                cwd=ROOT, env=env, capture_output=True)
        if r.returncode != 0:
            sys.exit(f"build of {name} failed:\n{r.stderr}")
    if rsync:
        shutil.copyfile(rsync, outdir / "rsync")
        return
    # The static rsync that the door runs is the one of the agent image.
    r = run(["docker", "build", "-q", "-f", "Dockerfile.agent", "-t", "xfsp-e2e-agent", "."], cwd=ROOT, capture_output=True)
    if r.returncode != 0:
        sys.exit(f"build of the agent image failed:\n{r.stderr}")
    cid = run(["docker", "create", "xfsp-e2e-agent"], capture_output=True).stdout.strip()
    try:
        r = run(["docker", "cp", f"{cid}:/usr/bin/rsync", str(outdir / "rsync")], capture_output=True)
        if r.returncode != 0:
            sys.exit(f"docker cp of rsync failed:\n{r.stderr}")
    finally:
        run(["docker", "rm", cid], capture_output=True)


def pod(name, node=None, privileged=False, host_mount=False, command=None, extra=None, door=False):
    spec = {"restartPolicy": "Never", "serviceAccountName": "xfsp",
            "containers": [{"name": "c", "image": "busybox:1.36", "command": command or ["sleep", "172800"]}]}
    if node:
        spec["nodeName"] = node
    c = spec["containers"][0]
    if privileged:
        c["securityContext"] = {"privileged": True}
    if host_mount:
        c["volumeMounts"] = [{"name": "h", "mountPath": MOUNT, "mountPropagation": "HostToContainer"}]
        spec["volumes"] = [{"name": "h", "hostPath": {"path": MOUNT, "type": "Directory"}}]
    if door:
        # The door of the agent: a host port, and a token of the pod's ServiceAccount for the
        # rsync that the test runs in the place of the agent of the source node.
        c["ports"] = [{"containerPort": DOOR_PORT, "hostPort": DOOR_PORT, "name": "door"}]
        c["volumeMounts"] = c.get("volumeMounts", []) + [{"name": "t", "mountPath": "/t"}]
        spec["volumes"] = spec.get("volumes", []) + [{"name": "t", "projected": {"sources": [
            {"serviceAccountToken": {"path": "token", "audience": AUDIENCE, "expirationSeconds": 7200}}]}}]
    if extra:
        extra(spec)
    return {"apiVersion": "v1", "kind": "Pod", "metadata": {"name": name, "namespace": NS}, "spec": spec}


def app_pod(name, pvc, command, node=None):
    def vol(spec):
        spec["volumes"] = [{"name": "d", "persistentVolumeClaim": {"claimName": pvc}}]
        spec["containers"][0]["volumeMounts"] = [{"name": "d", "mountPath": "/d"}]
        spec.pop("serviceAccountName", None)
        if node:
            spec["nodeSelector"] = {"kubernetes.io/hostname": node}
    return pod(name, command=command, extra=vol)


class Report:
    def __init__(self):
        self.cases = []

    def case(self, name, fn):
        t0 = time.time()
        try:
            fn()
            self.cases.append((name, time.time() - t0, None))
            print(f"PASS {name}")
        except Exception as e:  # a failed step is a failed test case
            self.cases.append((name, time.time() - t0, f"{type(e).__name__}: {e}"))
            print(f"FAIL {name}: {e}")

    def write(self, path):
        suite = ET.Element("testsuite", name="cluster_e2e", tests=str(len(self.cases)),
                           failures=str(sum(1 for c in self.cases if c[2])))
        for n, d, err in self.cases:
            tc = ET.SubElement(suite, "testcase", classname="cluster_e2e", name=n, time=f"{d:.2f}")
            if err:
                ET.SubElement(tc, "failure", message=err[:200]).text = err
        root = ET.Element("testsuites")
        root.append(suite)
        ET.ElementTree(root).write(path, encoding="utf-8", xml_declaration=True)

    @property
    def failed(self):
        return any(c[2] for c in self.cases)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--context", required=True)
    ap.add_argument("--workers", required=True, help="comma separated node names, each with the logs volume")
    ap.add_argument("--results", default=str(ROOT / "results"))
    ap.add_argument("--only-pinned", action="store_true", help="run only the pinned-volume cases (about 12 minutes with the move cases); the full run takes about 25")
    ap.add_argument("--only-rollback", action="store_true", help="run only the case that waits for rollbackTTL and orphanTTL after a real move (about 25 minutes)")
    ap.add_argument("--only-restart", action="store_true", help="run only the cases that kill an agent in the middle of a move (about 8 minutes)")
    a = ap.parse_args()
    nodes = a.workers.split(",")
    k = Cluster(a.context)
    rep = Report()
    procs = []
    results = pathlib.Path(a.results)
    results.mkdir(parents=True, exist_ok=True)
    state = {"only_pinned": a.only_pinned, "only_restart": a.only_restart, "only_rollback": a.only_rollback, "procs": procs}

    with tempfile.TemporaryDirectory() as tmp:
        tmp = pathlib.Path(tmp)
        state["tmp"] = tmp
        build(tmp)
        try:
            setup(k, nodes, tmp, procs, rep)
            scenarios(k, nodes, rep, state)
        finally:
            teardown(k, nodes, procs)
    rep.write(results / "cluster_e2e.xml")
    print(f"{len(rep.cases)} cases, {sum(1 for c in rep.cases if c[2])} failed")
    sys.exit(1 if rep.failed else 0)


def setup(k, nodes, tmp, procs, rep):
    k.apply(
        {"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": NS, "labels": {
            "pod-security.kubernetes.io/enforce": "privileged"}}},
        {"apiVersion": "v1", "kind": "ServiceAccount", "metadata": {"name": "xfsp", "namespace": NS}},
        {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole", "metadata": {"name": NS},
         "rules": [
             {"apiGroups": [""], "resources": ["persistentvolumes"], "verbs": ["get", "list", "watch", "create", "delete", "patch", "update"]},
             {"apiGroups": [""], "resources": ["persistentvolumeclaims"], "verbs": ["get", "list", "watch", "patch"]},
             {"apiGroups": [""], "resources": ["pods"], "verbs": ["get", "list", "watch"]},
             {"apiGroups": [""], "resources": ["nodes"], "verbs": ["get", "list", "watch", "patch"]},
             {"apiGroups": [""], "resources": ["events"], "verbs": ["create", "patch"]},
             {"apiGroups": ["storage.k8s.io"], "resources": ["storageclasses"], "verbs": ["get", "list", "watch"]},
             {"apiGroups": ["coordination.k8s.io"], "resources": ["leases"], "verbs": ["get", "list", "watch", "create", "update"]},
             {"apiGroups": ["authentication.k8s.io"], "resources": ["tokenreviews"], "verbs": ["create"]},
         ]},
        {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding", "metadata": {"name": NS},
         "roleRef": {"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": NS},
         "subjects": [{"kind": "ServiceAccount", "name": "xfsp", "namespace": NS}]},
        {"apiVersion": "storage.k8s.io/v1", "kind": "StorageClass", "metadata": {"name": CLASS},
         "provisioner": f"{GROUP}/node-local", "volumeBindingMode": "Immediate", "reclaimPolicy": "Delete",
         "parameters": {"basePath": BASE, "ackWait": "10s", "orphanTTL": "10m", "rollbackTTL": "10m", "maxFileAge": "1h",
                        "moveBandwidth": MOVE_BANDWIDTH}},
        {"apiVersion": "storage.k8s.io/v1", "kind": "StorageClass", "metadata": {"name": PINNED},
         "provisioner": f"{GROUP}/node-local", "volumeBindingMode": "WaitForFirstConsumer", "reclaimPolicy": "Delete",
         "parameters": {"basePath": BASE, "ackWait": "10s", "orphanTTL": "10m", "rollbackTTL": "10m", "maxFileAge": "1h",
                        "moveBandwidth": MOVE_BANDWIDTH}},
    )
    for n in nodes:
        k.apply(pod(f"agent-{n}", node=n, privileged=True, host_mount=True, door=True))
    k.apply(pod("provisioner", node=nodes[0]))
    for pod_name in [f"agent-{n}" for n in nodes] + ["provisioner"]:
        r = k.kc("-n", NS, "wait", "--for=condition=Ready", f"pod/{pod_name}", "--timeout=180s", check=False)
        if r.returncode != 0:  # say why: the events of the pod are gone with the namespace
            what = k.kc("-n", NS, "describe", "pod", pod_name, check=False).stdout[-2500:] + k.kc("-n", NS, "get", "pods", "-o", "wide", check=False).stdout
            raise RuntimeError(f"pod {pod_name} is not Ready: {r.stderr.strip()}\n{what}")
    for n in nodes:
        k.kc("-n", NS, "exec", f"agent-{n}", "--", "mkdir", "-p", BASE)
        k.kc("-n", NS, "cp", "--", str(tmp / "agent"), f"agent-{n}:/tmp/agent")
        k.kc("-n", NS, "cp", "--", str(tmp / "rsync"), f"agent-{n}:/tmp/rsync")
        k.kc("-n", NS, "exec", f"agent-{n}", "--", "chmod", "+x", "/tmp/agent", "/tmp/rsync")
    k.kc("-n", NS, "cp", "--", str(tmp / "provisioner"), "provisioner:/tmp/provisioner")
    k.kc("-n", NS, "exec", "provisioner", "--", "chmod", "+x", "/tmp/provisioner")
    for n in nodes:
        start_agent(k, n, tmp, procs)
    start_provisioner(k, tmp, procs)


def start_provisioner(k, tmp, procs, append=False):
    p = subprocess.Popen(
        [*k.base, "-n", NS, "exec", "provisioner", "--", "env", f"POD_NAMESPACE={NS}",
         "/tmp/provisioner", "--lease-name=xfsp-e2e", "--enable-move"], stdout=subprocess.DEVNULL,
        stderr=open(tmp / "provisioner.log", "a" if append else "w"), text=True)
    p.node = "provisioner"
    procs.append(p)
    return p


def kill_provisioner(k, procs):
    """Like kill_agent: kill -9 of the pid that pidof gives, then wait for the kubectl exec that ran it."""
    pids = k.kc("-n", NS, "exec", "provisioner", "--", "pidof", "provisioner", check=False).stdout.split()
    if not pids:
        raise AssertionError("no provisioner process")
    k.kc("-n", NS, "exec", "provisioner", "--", "kill", "-9", *pids, check=False)
    for p in procs:
        if getattr(p, "node", None) == "provisioner" and p.poll() is None:
            p.wait(timeout=30)


def start_agent(k, n, tmp, procs):
    """The agent of node n, run from its pod. The log is appended to, so a restart keeps what came before."""
    p = subprocess.Popen(
        [*k.base, "-n", NS, "exec", f"agent-{n}", "--", "env", f"NODE_NAME={n}",
         "/tmp/agent", f"--storage-class={CLASS},{PINNED}", f"--expected-mountpoint={MOUNT}", "--interval=5s",
         "--min-free-percent=1", f"--door-addr=:{DOOR_PORT}", f"--door-service-account={NS}/xfsp",
         "--rsync=/tmp/rsync", "--door-temp-dir=/tmp/door", "--move-token-file=/t/token"],
        stdout=subprocess.DEVNULL, stderr=open(tmp / f"agent-{n}.log", "a"), text=True)
    p.node = n
    procs.append(p)
    return p


def kill_agent(k, n, procs):
    """What a container restart does: the agent and everything it started (rsync, agent rsh) die at once.
    The pids come from pidof of the two program names; nothing is matched on command lines."""
    pids = []
    for prog in ("agent", "rsync"):
        r = k.kc("-n", NS, "exec", f"agent-{n}", "--", "pidof", prog, check=False)
        pids += r.stdout.split()
    if not pids:
        raise AssertionError(f"no agent process in the pod of {n}")
    k.kc("-n", NS, "exec", f"agent-{n}", "--", "kill", "-9", *pids, check=False)
    for p in procs:
        if getattr(p, "node", None) == n and p.poll() is None:
            p.wait(timeout=30)


def metrics_of(k, node):
    """The text of /metrics of the agent on a node, and the status of /readyz."""
    pod_name = f"agent-{node}"
    text = k.kc("-n", NS, "exec", pod_name, "--", "wget", "-qO-", "http://127.0.0.1:9090/metrics").stdout
    return text


def metric(text, name, **labels):
    """The value of one series of a Prometheus text, or None."""
    for line in text.splitlines():
        if line.startswith("#") or not line.startswith(name):
            continue
        head, _, val = line.rpartition(" ")
        series, _, lab = head.partition("{")
        if series != name:
            continue
        if all(f'{k}="{v}"' in lab for k, v in labels.items()):
            return float(val)
    return None


def ready_nodes(k):
    return sorted(n["metadata"]["name"] for n in k.get("nodes", "-l", f"{GROUP}/ready=true")["items"])


def scenarios(k, nodes, rep, state):
    def labels():
        got = k.wait_for("every node ready=true", lambda: ready_nodes(k) == sorted(nodes) and True, timeout=120)
        assert got
    rep.case("agents label the nodes ready", labels)
    if rep.failed:
        return
    if state.get("only_rollback"):
        rollback_scenarios(k, nodes, rep, state)
        return
    if state.get("only_restart"):
        restart_scenarios(k, nodes, rep, state)
        return
    if state.get("only_pinned"):
        pinned_scenarios(k, nodes, rep, state)
        return

    pvc = {"apiVersion": "v1", "kind": "PersistentVolumeClaim",
           "metadata": {"name": "data", "namespace": NS, "annotations": {f"{GROUP}/size": "8Mi"}},
           "spec": {"accessModes": ["ReadWriteOncePod"], "storageClassName": CLASS,
                    "resources": {"requests": {"storage": "1Gi"}}}}

    def provision():
        k.apply(pvc)
        k.wait_for("PVC Bound", lambda: k.get("-n", NS, "pvc", "data")["status"].get("phase") == "Bound")
        pv = k.get("pv", k.get("-n", NS, "pvc", "data")["spec"]["volumeName"])
        state["pv"] = pv["metadata"]["name"]
        ann = pv["metadata"]["annotations"]
        assert pv["spec"]["local"]["path"].startswith(BASE + "/xfsp-e2e_data_"), pv["spec"]["local"]
        assert pv["spec"]["persistentVolumeReclaimPolicy"] == "Delete"
        k.wait_for("an ack from every node", lambda: all(f"ack.{GROUP}/{n}" in k.get("pv", state["pv"])["metadata"]["annotations"] for n in nodes))
        ann = k.get("pv", state["pv"])["metadata"]["annotations"]
        for n in nodes:
            assert ann[f"ack.{GROUP}/{n}"] == str(8 * MIB), ann
    rep.case("PVC becomes a PV, every node acknowledges 8 MiB", provision)

    def quota_enforced():
        k.apply(app_pod("app-1", "data", ["sh", "-c", "df -k /d | tail -1; dd if=/dev/zero of=/d/f bs=1M count=20 2>&1; ls -l /d/f; sleep 600"], node=nodes[1]))
        k.wait_for("app-1 running", lambda: k.get("-n", NS, "pod", "app-1")["status"].get("phase") == "Running", timeout=120)
        out = k.wait_for("dd finished", lambda: "No space left" in k.kc("-n", NS, "logs", "app-1").stdout and k.kc("-n", NS, "logs", "app-1").stdout)
        assert " 8192 " in out.splitlines()[0] or "8192" in out.splitlines()[0], "df does not show the 8 MiB quota:\n" + out
        size = [l for l in out.splitlines() if l.startswith("-rw") and l.endswith("/d/f")]
        assert size, out
        n = int(size[0].split()[4])
        assert 6 * MIB <= n <= 8 * MIB, f"file size {n}\n{out}"
    rep.case("write past the limit stops with ENOSPC and df shows the quota", quota_enforced)

    def agent_metrics():
        # The numbers are those of the last pass, at most one interval (5 s) old.
        def filled():
            t = metrics_of(k, nodes[1])
            u = metric(t, "xfsprovisioner_volume_used_bytes", namespace=NS, pvc="data")
            return t if u and u >= 6 * MIB else None
        text = k.wait_for("usage in the metrics", filled, timeout=30, every=2)
        used = metric(text, "xfsprovisioner_volume_used_bytes", namespace=NS, pvc="data")
        limit = metric(text, "xfsprovisioner_volume_limit_bytes", namespace=NS, pvc="data")
        req = metric(text, "xfsprovisioner_volume_requested_limit_bytes", namespace=NS, pvc="data")
        assert used is not None and 6 * MIB <= used <= 8 * MIB, f"used {used}"
        assert limit == 8 * MIB and req == 8 * MIB, f"limit {limit} requested {req}"
        assert metric(text, "xfsprovisioner_node_ready") == 1.0
        assert metric(text, "xfsprovisioner_node_ready_reason", reason="ok") == 1.0
        assert metric(text, "xfsprovisioner_fs_size_bytes") > 1 << 30
        assert metric(text, "xfsprovisioner_volume_unused_seconds", namespace=NS, pvc="data") == 0.0, "a pod uses it"
        # Another node has the directory too, and no pod uses it there.
        other = metrics_of(k, nodes[0])
        assert metric(other, "xfsprovisioner_volume_unused_seconds", namespace=NS, pvc="data") > 0
        for path in ("healthz", "readyz"):
            r = k.kc("-n", NS, "exec", f"agent-{nodes[1]}", "--", "wget", "-qO-", f"http://127.0.0.1:9090/{path}")
            assert r.stdout.strip() == "ok", (path, r.stdout)
    rep.case("agent /metrics shows usage, limit, readiness; /healthz and /readyz answer", agent_metrics)

    def second_pod_pending():
        k.apply(app_pod("app-2", "data", ["sleep", "600"], node=nodes[2]))
        def pending():
            p = k.get("-n", NS, "pod", "app-2")
            ev = k.kc("-n", NS, "get", "events", "--field-selector", "involvedObject.name=app-2", "-o", "json").stdout
            return p["status"].get("phase") == "Pending" and "ReadWriteOncePod" in ev
        k.wait_for("app-2 Pending with the RWOP message", pending, timeout=60)
        time.sleep(10)
        assert k.get("-n", NS, "pod", "app-2")["status"].get("phase") == "Pending", "second pod started"
    rep.case("a second pod on the same PVC stays Pending (RWOP)", second_pod_pending)

    def resize():
        k.kc("-n", NS, "annotate", "pvc", "data", f"{GROUP}/size=16Mi", "--overwrite")
        k.wait_for("ack 16 MiB", lambda: all(k.get("pv", state["pv"])["metadata"]["annotations"].get(f"ack.{GROUP}/{n}") == str(16 * MIB) for n in nodes), timeout=60)
        r = k.kc("-n", NS, "exec", "app-1", "--", "sh", "-c", "df -k /d | tail -1 && dd if=/dev/zero of=/d/g bs=1M count=6 2>&1; ls -l /d/g", check=False)
        assert "No space left" not in r.stdout, r.stdout
        assert " 16384 " in r.stdout.splitlines()[0], r.stdout
    rep.case("raising the annotation raises the limit while the pod runs", resize)

    def lower():
        k.kc("-n", NS, "annotate", "pvc", "data", f"{GROUP}/size=2Mi", "--overwrite")
        k.wait_for("ack 2 MiB", lambda: all(k.get("pv", state["pv"])["metadata"]["annotations"].get(f"ack.{GROUP}/{n}") == str(2 * MIB) for n in nodes), timeout=60)
        r = k.kc("-n", NS, "exec", "app-1", "--", "sh", "-c", "ls -l /d/f; dd if=/dev/zero of=/d/h bs=1M count=1 2>&1; true", check=False)
        assert "No space left" in r.stdout, r.stdout
        assert "/d/f" in r.stdout, r.stdout
    rep.case("lowering below the usage keeps files and refuses new writes", lower)

    def bad_annotation():
        k.kc("-n", NS, "annotate", "pvc", "data", f"{GROUP}/size=lots", "--overwrite")
        time.sleep(12)
        ann = k.get("pv", state["pv"])["metadata"]["annotations"]
        assert all(ann[f"ack.{GROUP}/{n}"] == str(2 * MIB) for n in nodes), ann
        ev = k.kc("get", "events", "-A", "--field-selector", f"involvedObject.name={state['pv']}", "-o", "json").stdout
        assert "SizeRefused" in ev, ev[:500]
    rep.case("a bad annotation keeps the limit and gives an Event", bad_annotation)

    def other_node_empty():
        k.kc("-n", NS, "annotate", "pvc", "data", f"{GROUP}/size=8Mi", "--overwrite")
        k.kc("-n", NS, "delete", "pod", "app-1", "app-2", "--wait=true", "--timeout=90s")
        k.apply(app_pod("app-3", "data", ["sh", "-c", "ls -A /d | wc -l; sleep 600"], node=nodes[2]))
        k.wait_for("app-3 running", lambda: k.get("-n", NS, "pod", "app-3")["status"].get("phase") == "Running", timeout=120)
        out = k.wait_for("app-3 output", lambda: k.kc("-n", NS, "logs", "app-3").stdout.strip())
        assert out == "0", f"the other node's directory is not empty: {out!r}"
    rep.case("the pod on another node sees an empty directory with the quota", other_node_empty)

    def delete_removes_pv():
        k.kc("-n", NS, "delete", "pod", "app-3", "--wait=true", "--timeout=90s")
        k.kc("-n", NS, "delete", "pvc", "data", "--wait=true", "--timeout=60s")
        k.wait_for("PV gone", lambda: k.kc("get", "pv", state["pv"], check=False).returncode != 0, timeout=60)
    rep.case("deleting the PVC removes the PV", delete_removes_pv)

    t_deleted = time.time()
    state["t_deleted"] = t_deleted
    rep.case("agent metrics count the orphan directory after the PV is gone", lambda: orphan_counted(k, nodes))

    def aged_setup():
        aged = json.loads(json.dumps(pvc))
        aged["metadata"]["name"] = "aged"
        k.apply(aged)
        k.wait_for("aged Bound", lambda: k.get("-n", NS, "pvc", "aged")["status"].get("phase") == "Bound")
        k.apply(app_pod("app-4", "aged", ["sh", "-c",
            "echo old > /d/old.log && echo new > /d/new.log && mkdir /d/sub && echo o > /d/sub/o.log && "
            "touch -t 202601010000 /d/old.log /d/sub/o.log && ls -l /d && sleep 600"], node=nodes[1]))
        k.wait_for("files made", lambda: "new.log" in k.kc("-n", NS, "logs", "app-4").stdout)
        k.kc("-n", NS, "delete", "pod", "app-4", "--wait=true", "--timeout=90s")
        state["t_unused"] = time.time()
        d = [x for x in k.kc("-n", NS, "exec", f"agent-{nodes[1]}", "--", "ls", BASE).stdout.split() if "_aged_" in x]
        assert len(d) == 1, d
        state["aged_dir"] = f"{BASE}/{d[0]}"
    rep.case("a volume with old and new files is made and left unused", aged_setup)

    def invalid_pvc():
        bad = json.loads(json.dumps(pvc))
        bad["metadata"]["name"] = "bad"
        bad["spec"]["accessModes"] = ["ReadWriteOnce"]
        k.apply(bad)
        def refused():
            ev = k.kc("-n", NS, "get", "events", "--field-selector", "involvedObject.name=bad", "-o", "json").stdout
            return "ReadWriteOncePod" in ev and "ProvisioningFailed" in ev
        k.wait_for("a refusal Event", refused, timeout=40)
        assert k.get("-n", NS, "pvc", "bad")["status"].get("phase") == "Pending"
    rep.case("a PVC with another access mode is refused with an Event", invalid_pvc)

    def early_keep():
        # Before the TTL the orphan must still be there.
        left = k.kc("-n", NS, "exec", f"agent-{nodes[0]}", "--", "ls", BASE).stdout.split()
        assert any(x.startswith("xfsp-e2e_data_") for x in left), f"removed early: {left}"
    rep.case("the orphan directory is still there before orphanTTL", early_keep)

    def orphan_removed():
        wait = state["t_deleted"] + 11 * 60 + 90 - time.time()  # TTL 10m, plus the agent interval and slack
        def gone():
            for n in nodes:
                left = k.kc("-n", NS, "exec", f"agent-{n}", "--", "ls", BASE).stdout.split()
                if any(x.startswith("xfsp-e2e_data_") for x in left):
                    return False
            return True
        k.wait_for("orphan directories removed on every node", gone, timeout=max(wait, 60), every=10)
        assert time.time() - state["t_deleted"] >= 10 * 60, "removed before 10 minutes"
        left = k.kc("-n", NS, "exec", f"agent-{nodes[1]}", "--", "ls", BASE).stdout.split()
        assert any("_aged_" in x for x in left), "the live volume was removed"
    rep.case("orphan directories are removed on every node after orphanTTL", orphan_removed)

    def pruned():
        def done():
            r = k.kc("-n", NS, "exec", f"agent-{nodes[1]}", "--", "ls", "-R", state["aged_dir"], check=False).stdout
            return "old.log" not in r and "o.log" not in r and r
        out = k.wait_for("old files removed", done, timeout=180, every=10)
        assert "new.log" in out, f"a new file was removed: {out}"
        assert time.time() - state["t_unused"] >= 10 * 60, "pruned before 10 minutes of idleness"
        assert "sub:" in out, "a new (empty) directory must stay: " + out
    rep.case("maxFileAge removes old files of an unused volume and keeps new ones", pruned)

    def counters():
        text = metrics_of(k, nodes[1])
        assert metric(text, "xfsprovisioner_orphans_removed_total") >= 1, "orphan counter"
        assert metric(text, "xfsprovisioner_files_pruned_total") >= 2, "pruned counter"
        assert metric(text, "xfsprovisioner_volume_used_bytes", namespace=NS, pvc="data") is None, "the series of a removed volume stays"
    rep.case("counters count the removals and the series of a removed volume are gone", counters)

    # Last: a pinned volume leaves an orphan directory that the cases above count.
    pinned_scenarios(k, nodes, rep, state)




def pinned_scenarios(k, nodes, rep, state):
    """A class with WaitForFirstConsumer: the volume belongs to the node the scheduler chose."""
    pvc = {"apiVersion": "v1", "kind": "PersistentVolumeClaim",
           "metadata": {"name": "pin", "namespace": NS, "annotations": {f"{GROUP}/size": "8Mi"}},
           "spec": {"accessModes": ["ReadWriteOncePod"], "storageClassName": PINNED,
                    "resources": {"requests": {"storage": "1Gi"}}}}

    def events_of(name):
        return k.kc("-n", NS, "get", "events", "--field-selector", f"involvedObject.name={name}", "-o", "json").stdout

    def running(name):
        return k.get("-n", NS, "pod", name)["status"].get("phase") == "Running"

    def provision():
        k.apply(pvc)
        time.sleep(8)  # nothing may happen before a pod is scheduled
        assert k.get("-n", NS, "pvc", "pin")["status"].get("phase") == "Pending", "bound before any pod"
        assert not k.get("-n", NS, "pvc", "pin")["spec"].get("volumeName"), "a PV was made before any pod"
        k.apply(app_pod("pin-1", "pin", ["sh", "-c",
            "echo kept > /d/kept.txt; df -k /d | tail -1; dd if=/dev/zero of=/d/f bs=1M count=20 2>&1; sleep 600"]))
        k.wait_for("pin-1 running", lambda: running("pin-1"), timeout=150)
        node = k.get("-n", NS, "pod", "pin-1")["spec"]["nodeName"]
        assert node in nodes, f"the scheduler chose {node}"
        state["pin_node"] = node
        pvname = k.get("-n", NS, "pvc", "pin")["spec"]["volumeName"]
        state["pin_pv"] = pvname
        pv = k.get("pv", pvname)
        assert pv["metadata"]["annotations"][f"{GROUP}/node"] == node, pv["metadata"]["annotations"]
        host = k.get("node", node)["metadata"]["labels"]["kubernetes.io/hostname"]
        exprs = {e["key"]: e["values"] for t in pv["spec"]["nodeAffinity"]["required"]["nodeSelectorTerms"]
                 for e in t["matchExpressions"]}
        assert exprs.get("kubernetes.io/hostname") == [host] and exprs.get(f"{GROUP}/ready") == ["true"], exprs
    rep.case("pinned: nothing is made before a pod is scheduled; then the PV names that node", provision)

    def only_that_node():
        node = state["pin_node"]
        k.wait_for("ack of the node", lambda: f"ack.{GROUP}/{node}" in k.get("pv", state["pin_pv"])["metadata"]["annotations"], timeout=60)
        time.sleep(12)  # two agent intervals: another agent would have written its ack by now
        ann = k.get("pv", state["pin_pv"])["metadata"]["annotations"]
        acks = sorted(x for x in ann if x.startswith(f"ack.{GROUP}/"))
        assert acks == [f"ack.{GROUP}/{node}"], acks
        for n in nodes:
            left = k.kc("-n", NS, "exec", f"agent-{n}", "--", "ls", BASE).stdout.split()
            has = any(x.startswith("xfsp-e2e_pin_") for x in left)
            assert has == (n == node), f"{n}: directory present={has}, pinned to {node}"
    rep.case("pinned: only the agent of that node makes the directory and acks", only_that_node)

    def quota():
        out = k.wait_for("dd finished", lambda: "No space left" in k.kc("-n", NS, "logs", "pin-1").stdout and k.kc("-n", NS, "logs", "pin-1").stdout)
        assert "8192" in out.splitlines()[0], "df does not show the 8 MiB quota:\n" + out
    rep.case("pinned: the quota is enforced", quota)

    def comes_back():
        k.kc("-n", NS, "delete", "pod", "pin-1", "--wait=true", "--timeout=90s")
        k.apply(app_pod("pin-2", "pin", ["sh", "-c", "cat /d/kept.txt; sleep 600"]))
        k.wait_for("pin-2 running", lambda: running("pin-2"), timeout=150)
        assert k.get("-n", NS, "pod", "pin-2")["spec"]["nodeName"] == state["pin_node"], "the pod moved"
        out = k.wait_for("pin-2 output", lambda: k.kc("-n", NS, "logs", "pin-2").stdout.strip())
        assert out == "kept", f"the files are gone: {out!r}"
    rep.case("pinned: a recreated pod lands on the same node and sees its files", comes_back)

    def not_elsewhere():
        k.kc("-n", NS, "delete", "pod", "pin-2", "--wait=true", "--timeout=90s")
        other = [n for n in nodes if n != state["pin_node"]][0]
        k.apply(app_pod("pin-3", "pin", ["sleep", "600"], node=other))
        def failed():
            items = json.loads(events_of("pin-3"))["items"]
            return [e["message"] for e in items if e.get("reason") == "FailedScheduling"]
        msgs = k.wait_for("a FailedScheduling event", failed, timeout=60)
        # The message says which part refused; the volume must be among the reasons.
        assert any("didn't match PersistentVolume's node affinity" in m for m in msgs), msgs
        time.sleep(10)
        assert k.get("-n", NS, "pod", "pin-3")["status"].get("phase") == "Pending", "the pod started on another node"
        k.kc("-n", NS, "delete", "pod", "pin-3", "--wait=true", "--timeout=90s")
    rep.case("pinned: a pod forced to another node stays Pending, never gets an empty directory", not_elsewhere)

    def ghost_node():
        g = json.loads(json.dumps(pvc))
        g["metadata"]["name"] = "ghost"
        g["metadata"]["annotations"]["volume.kubernetes.io/selected-node"] = "no-such-node"
        k.apply(g)
        k.wait_for("NodeNotReady", lambda: "NodeNotReady" in events_of("ghost"), timeout=40)
        k.wait_for("the choice is removed", lambda: "volume.kubernetes.io/selected-node" not in
                   k.get("-n", NS, "pvc", "ghost")["metadata"].get("annotations", {}), timeout=30)
        assert not k.get("-n", NS, "pvc", "ghost")["spec"].get("volumeName"), "a PV was made for a missing node"
        k.kc("-n", NS, "delete", "pvc", "ghost", "--wait=true", "--timeout=60s")
    rep.case("pinned: a chosen node that does not exist gives NodeNotReady and the choice is removed", ghost_node)

    def read_write_once():
        rwo = json.loads(json.dumps(pvc))
        rwo["metadata"]["name"] = "shared"
        rwo["spec"]["accessModes"] = ["ReadWriteOnce"]
        k.apply(rwo)
        k.apply(app_pod("sh-1", "shared", ["sh", "-c", "echo one > /d/a; sleep 600"]))
        k.wait_for("sh-1 running", lambda: running("sh-1"), timeout=150)
        node = k.get("-n", NS, "pod", "sh-1")["spec"]["nodeName"]
        k.apply(app_pod("sh-2", "shared", ["sh", "-c", "cat /d/a; sleep 600"]))  # no node chosen by us
        k.wait_for("sh-2 running", lambda: running("sh-2"), timeout=150)
        assert k.get("-n", NS, "pod", "sh-2")["spec"]["nodeName"] == node, "the second pod left the pinned node"
        out = k.wait_for("sh-2 output", lambda: k.kc("-n", NS, "logs", "sh-2").stdout.strip())
        assert out == "one", f"the second pod does not see the file: {out!r}"
        pv = k.get("pv", k.get("-n", NS, "pvc", "shared")["spec"]["volumeName"])
        assert pv["spec"]["accessModes"] == ["ReadWriteOnce"], pv["spec"]["accessModes"]
        k.kc("-n", NS, "delete", "pod", "sh-1", "sh-2", "--wait=true", "--timeout=90s")
        k.kc("-n", NS, "delete", "pvc", "shared", "--wait=true", "--timeout=60s")
        # The floating class must still refuse it (the case of the refused access mode covers RWO there).
    rep.case("pinned: ReadWriteOnce lets two pods share the volume, both on its node", read_write_once)

    def replaced_on_other_node():
        """The PV made by the provisioner is deleted and made again on another node (step 4 of SPEC 5.5)."""
        old, node = state["pin_pv"], state["pin_node"]
        other = [n for n in nodes if n != node][0]
        pv = k.get("pv", old)
        uid = k.get("-n", NS, "pvc", "pin")["metadata"]["uid"]
        # Earlier cases leave orphan directories (the PV of "shared" goes a few seconds after its PVC):
        # count them once they are all counted, then compare.
        k.wait_for("the PV of 'shared' is gone", lambda: not any(
            (p["spec"].get("claimRef") or {}).get("name") == "shared" for p in k.get("pv")["items"]), timeout=60)
        time.sleep(12)  # two agent intervals
        orphans_before = metric(metrics_of(k, node), "xfsprovisioner_orphan_dirs")
        k.kc("patch", "pv", old, "--type=merge", "-p", '{"spec":{"persistentVolumeReclaimPolicy":"Retain"}}')
        k.kc("delete", "pv", old, "--wait=false")
        k.kc("patch", "pv", old, "--type=merge", "-p", '{"metadata":{"finalizers":null}}')
        k.wait_for("old PV gone", lambda: k.kc("get", "pv", old, check=False).returncode != 0, timeout=30)
        host = k.get("node", other)["metadata"]["labels"]["kubernetes.io/hostname"]
        ann = {a: v for a, v in pv["metadata"]["annotations"].items() if not a.startswith(f"ack.{GROUP}/")}
        ann[f"{GROUP}/node"] = other
        ann[f"{GROUP}/moved-from"] = f"{node}:{pv['spec']['local']['path']}:{pv['metadata']['uid']}"
        for t in pv["spec"]["nodeAffinity"]["required"]["nodeSelectorTerms"]:
            for e in t["matchExpressions"]:
                if e["key"] == "kubernetes.io/hostname":
                    e["values"] = [host]
        new = {"apiVersion": "v1", "kind": "PersistentVolume",
               "metadata": {"name": old, "annotations": ann, "labels": pv["metadata"].get("labels", {})},
               "spec": {**{key: val for key, val in pv["spec"].items() if key != "claimRef"},
                        "claimRef": {"apiVersion": "v1", "kind": "PersistentVolumeClaim", "name": "pin",
                                     "namespace": NS, "uid": uid}}}
        k.apply(new)
        k.wait_for("PVC bound again", lambda: k.get("-n", NS, "pvc", "pin")["status"].get("phase") == "Bound", timeout=30)
        k.wait_for("ack of the target node", lambda: f"ack.{GROUP}/{other}" in k.get("pv", old)["metadata"]["annotations"], timeout=60)
        time.sleep(12)  # two agent intervals: the old node must not ack a PV pinned elsewhere
        acks = sorted(x for x in k.get("pv", old)["metadata"]["annotations"] if x.startswith(f"ack.{GROUP}/"))
        assert acks == [f"ack.{GROUP}/{other}"], acks
        left = k.kc("-n", NS, "exec", f"agent-{other}", "--", "ls", BASE).stdout.split()
        assert any(x.startswith("xfsp-e2e_pin_") for x in left), f"no directory on {other}: {left}"
        # The old node keeps its directory as a rollback copy: counted as kept, not as an orphan.
        k.wait_for("the old node counts a kept volume",
                   lambda: metric(metrics_of(k, node), "xfsprovisioner_kept_volumes") == 1.0, timeout=40, every=3)
        now_orphans = metric(metrics_of(k, node), "xfsprovisioner_orphan_dirs")
        assert now_orphans == orphans_before, f"the old directory is counted as an orphan ({orphans_before} before, {now_orphans} now)"
        left = k.kc("-n", NS, "exec", f"agent-{node}", "--", "ls", BASE).stdout.split()
        assert any(x.startswith("xfsp-e2e_pin_") for x in left), f"the old directory is gone from {node}: {left}"
        k.apply(app_pod("pin-4", "pin", ["sh", "-c", "ls /d; df -k /d | tail -1; dd if=/dev/zero of=/d/f bs=1M count=20 2>&1; sleep 600"]))
        k.wait_for("pin-4 running", lambda: running("pin-4"), timeout=150)
        assert k.get("-n", NS, "pod", "pin-4")["spec"]["nodeName"] == other, "the pod is not on the target node"
        out = k.wait_for("dd finished", lambda: "No space left" in k.kc("-n", NS, "logs", "pin-4").stdout and k.kc("-n", NS, "logs", "pin-4").stdout)
        assert "8192" in out, "the quota is not applied on the target node:\n" + out
        k.kc("-n", NS, "delete", "pod", "pin-4", "--wait=true", "--timeout=90s")
        state["pin_node"] = other
    rep.case("pinned: a PV made again on another node is accepted by that agent (directory, quota, ack)", replaced_on_other_node)

    move_scenarios(k, nodes, rep, state)
    restart_scenarios(k, nodes, rep, state)

    def delete():
        k.kc("-n", NS, "delete", "pvc", "pin", "--wait=true", "--timeout=60s")
        k.wait_for("PV gone", lambda: k.kc("get", "pv", state["pin_pv"], check=False).returncode != 0, timeout=60)
    rep.case("pinned: deleting the PVC removes the PV", delete)


def move_scenarios(k, nodes, rep, state):
    """The move of a volume (SPEC 5.5) with the real agents: the source agent pushes the data through the door of
    the target agent with the real rsync, while a pod of the test runs on the source node. The test does only
    what the caller does: it sets move-to and scales the workload to 0 (deletes the pod)."""
    pvc = {"apiVersion": "v1", "kind": "PersistentVolumeClaim",
           "metadata": {"name": "mv", "namespace": NS, "annotations": {f"{GROUP}/size": "8Mi"}},
           "spec": {"accessModes": ["ReadWriteOncePod"], "storageClassName": PINNED,
                    "resources": {"requests": {"storage": "1Gi"}}}}
    mv = {}

    def ann(kind, name, **kv):
        for key, val in kv.items():
            k.kc(*(["-n", NS] if kind == "pvc" else []), "annotate", kind, name, f"{GROUP}/{key.replace('_', '-')}={val}", "--overwrite")

    def unann(kind, name, key):
        k.kc(*(["-n", NS] if kind == "pvc" else []), "annotate", kind, name, f"{GROUP}/{key}-")

    def pvc_ann(key):
        return k.get("-n", NS, "pvc", "mv")["metadata"].get("annotations", {}).get(f"{GROUP}/{key}")

    def pv_ann(key):
        return k.get("pv", mv["pv"])["metadata"].get("annotations", {}).get(f"{GROUP}/{key}")

    def state_is(want, timeout=30):
        return k.wait_for(f"move-state {want}", lambda: pvc_ann("move-state") == want or (want.endswith("*") and (pvc_ann("move-state") or "").startswith(want[:-1])) and pvc_ann("move-state"), timeout=timeout, every=1)

    def prepare():
        k.apply(pvc)
        k.apply(app_pod("mv-1", "mv", ["sh", "-c", "echo data > /d/f; ln /d/f /d/hard; head -c 3000000 /dev/urandom > /d/big; sleep 600"]))
        k.wait_for("mv-1 running", lambda: k.get("-n", NS, "pod", "mv-1")["status"].get("phase") == "Running", timeout=150)
        mv["node"] = k.get("-n", NS, "pod", "mv-1")["spec"]["nodeName"]
        mv["other"] = [n for n in nodes if n != mv["node"]][0]
        mv["pv"] = k.get("-n", NS, "pvc", "mv")["spec"]["volumeName"]
        mv["olduid"] = k.get("pv", mv["pv"])["metadata"]["uid"]
        mv["dir"] = k.get("pv", mv["pv"])["spec"]["local"]["path"].rsplit("/", 1)[1]
        # The pod stays: the first passes of a move run while the workload runs.
    rep.case("move: a pinned volume is made for the test, its pod keeps running", prepare)

    def refused():
        ann("pvc", "mv", move_to="no-such-node")
        got = state_is("failed*", 30)
        assert "does not exist" in got, got
        time.sleep(6)
        assert pvc_ann("move-state") == got, "a failed move changed by itself"
        ann("pvc", "mv", move_to=mv["node"])  # the node it is on
        time.sleep(3)
        assert pvc_ann("move-state") == got, "a failed move is not sticky"
        unann("pvc", "mv", "move-to")
        k.wait_for("failed state cleared", lambda: pvc_ann("move-state") is None, timeout=30)
        assert pv_ann("move-target") is None, "a refused move marked the PV"
    rep.case("move: a move to a missing node is refused with the reason, and is cleared when move-to goes", refused)

    def cancelled():
        ann("pvc", "mv", move_to=mv["other"])
        # "copying" can last less than a second (the incoming directory may be there already), so the test
        # waits for what stays: the target on the PV.
        k.wait_for("the move is accepted", lambda: pv_ann("move-target") == mv["other"], timeout=40)
        # The agents copy while the pod runs; the move then waits for the caller to stop the workload.
        state_is("ready-to-stop", 120)
        assert pv_ann("move-passes-done") == "2", pv_ann("move-passes-done")
        assert pv_ann("move-source-idle") is None, "idle although the pod runs"
        unann("pvc", "mv", "move-to")
        k.wait_for("cancelled", lambda: pvc_ann("move-state") is None and pv_ann("move-target") is None, timeout=30)
        time.sleep(8)  # a late signal of a run that was still going would show now
        for key in ("move-passes-done", "move-source-idle", "move-final-done", "move-incoming", "move-error"):
            assert pv_ann(key) is None, f"a signal of the cancelled move is left: {key}"
        assert k.get("pv", mv["pv"])["metadata"]["uid"] == mv["olduid"], "a cancelled move changed the PV"
    rep.case("move: a move cancelled before the switch leaves no trace", cancelled)

    def kept(node):
        return metric(metrics_of(k, node), "xfsprovisioner_kept_volumes")

    def with_logs(fn):
        """On a failure add what the move looked like: the PV annotations and the tails of both agent logs."""
        def run():
            try:
                fn()
            except Exception as e:
                extra = [f"PV annotations: {json.dumps(k.get('pv', mv['pv'])['metadata'].get('annotations', {}), indent=1)}"]
                for n in (mv["node"], mv["other"]):
                    extra.append(f"log of the agent of {n}:\n" + "\n".join((state["tmp"] / f"agent-{n}.log").read_text().splitlines()[-25:]))
                raise type(e)(f"{e}\n" + "\n".join(extra)) from None
        return run

    def switched():
        mv["kept_before"] = kept(mv["node"])  # earlier cases leave kept volumes too
        ann("pvc", "mv", move_to=mv["other"])
        k.wait_for("the move is accepted", lambda: pv_ann("move-target") == mv["other"], timeout=40)
        # The agent of the target node makes the incoming directory and says so.
        k.wait_for("the incoming directory is ready", lambda: pv_ann("move-incoming") == mv["other"], timeout=40)
        left = k.kc("-n", NS, "exec", f"agent-{mv['other']}", "--", "ls", BASE).stdout.split()
        assert any(x.startswith("xfsp-e2e_mv_") for x in left), f"no incoming directory on {mv['other']}: {left}"
        node = k.get("node", mv["other"])
        assert len(node["metadata"]["annotations"][f"{GROUP}/door-fingerprint"]) == 64, node["metadata"]["annotations"]
        # The agent of the source node copies while the pod runs.
        state_is("ready-to-stop", 120)
        assert pv_ann("move-passes-done") == "2"
        # What the workload writes after the passes must come with the last one.
        k.kc("-n", NS, "exec", "mv-1", "--", "sh", "-c", "echo changed >> /d/f; echo late > /d/late; sync")
        # The caller scales the workload to 0.
        k.kc("-n", NS, "delete", "pod", "mv-1", "--wait=true", "--timeout=90s")
        # From the idle signal to the switch takes about a second, so the test does not wait for the states in
        # between (final-copy, the rename); it checks what they left behind once the move is done.
        state_is("done", 180)
        assert pvc_ann("move-to") is None and pvc_ann("move-journal") is None, "move-to or the journal is left on the PVC"
        # The source directory was renamed, and no empty directory took its place.
        on_source = k.kc("-n", NS, "exec", f"agent-{mv['node']}", "--", "ls", BASE).stdout.split()
        assert f"{mv['dir']}.moved" in on_source and mv["dir"] not in on_source, f"directories on the old node: {on_source}"
        pv = k.get("pv", mv["pv"])
        a = pv["metadata"]["annotations"]
        assert pv["metadata"]["uid"] != mv["olduid"], "the PV was not replaced"
        assert a[f"{GROUP}/node"] == mv["other"], a
        assert a[f"{GROUP}/moved-from"].startswith(f"{mv['node']}:") and a[f"{GROUP}/moved-from"].endswith(":" + mv["olduid"]), a
        assert pv["spec"]["persistentVolumeReclaimPolicy"] == "Delete", pv["spec"]["persistentVolumeReclaimPolicy"]
        k.wait_for("PVC Bound again", lambda: k.get("-n", NS, "pvc", "mv")["status"].get("phase") == "Bound", timeout=30)
        # The agent of the target node adopts the incoming directory for the new PV and acks it.
        k.wait_for("ack of the target node", lambda: f"ack.{GROUP}/{mv['other']}" in k.get("pv", mv["pv"])["metadata"]["annotations"], timeout=60)
        # The agent of the source node keeps its old directory as a rollback copy, with the data.
        k.wait_for("the old node counts a kept volume", lambda: kept(mv["node"]) == mv["kept_before"] + 1, timeout=40, every=3)
        kept_files = k.kc("-n", NS, "exec", f"agent-{mv['node']}", "--", "ls", f"{BASE}/{mv['dir']}.moved").stdout.split()
        assert "late" in kept_files and "big" in kept_files, f"the rollback copy lacks files: {kept_files}"
        k.apply(app_pod("mv-2", "mv", ["sh", "-c", "cat /d/f /d/late; stat -c %i /d/f /d/hard; wc -c < /d/big; sleep 600"]))
        k.wait_for("mv-2 running", lambda: k.get("-n", NS, "pod", "mv-2")["status"].get("phase") == "Running", timeout=150)
        assert k.get("-n", NS, "pod", "mv-2")["spec"]["nodeName"] == mv["other"], "the pod is not on the target node"
        got = k.wait_for("mv-2 output", lambda: k.kc("-n", NS, "logs", "mv-2").stdout.split())
        assert got[:3] == ["data", "changed", "late"], f"the files did not come along, or the last pass lost a change: {got}"
        assert got[3] == got[4], f"the hard link was lost: {got}"
        assert got[5] == "3000000", f"the big file is not whole: {got}"
        k.kc("-n", NS, "delete", "pod", "mv-2", "--wait=true", "--timeout=90s")
    rep.case("move: a full move with the real agents (passes while the pod runs, last pass after it stops) replaces the PV and the data arrives", with_logs(switched))

    def confirmed():
        assert pv_ann("moved-from") is not None
        ann("pvc", "mv", move_confirm="true")
        k.wait_for("moved-from dropped", lambda: pv_ann("moved-from") is None and pvc_ann("move-confirm") is None, timeout=30)
        k.wait_for("the old node counts no kept volume", lambda: kept(mv["node"]) == mv["kept_before"], timeout=40, every=3)
    rep.case("move: move-confirm drops the rollback copy", confirmed)

    def cleanup():
        k.kc("-n", NS, "delete", "pvc", "mv", "--wait=true", "--timeout=60s")
        k.wait_for("PV gone", lambda: k.kc("get", "pv", mv["pv"], check=False).returncode != 0, timeout=60)
    rep.case("move: deleting the PVC removes the new PV", cleanup)


def restart_scenarios(k, nodes, rep, state):
    """A move whose agent is killed and started again in the middle (what a container restart does). The data
    is 300 MB of random bytes, so that a pass lasts for seconds and the kill falls into it; the test waits
    for the log line that says what the agents are doing and kills at once. The end must be the same as
    without a kill: the move is done and the content is the same (sha256)."""
    log = lambda n: (state["tmp"] / f"agent-{n}.log")
    count = lambda n, text: log(n).read_text().count(text)
    procs = state["procs"]

    def one(tag, victim, trigger):
        try:
            _one(tag, victim, trigger)
        except Exception as e:
            name = f"rs-{tag}"
            extra = []
            for what in (["-n", NS, "get", "pods,pvc", "-o", "wide"], ["get", "pv", "-o", "wide"],
                         ["-n", NS, "describe", "pod", f"{name}-2"], ["get", "nodes", "-L", f"{GROUP}/ready"]):
                extra.append("$ kubectl " + " ".join(what) + "\n" + k.kc(*what, check=False).stdout[-1800:])
            for n in nodes:
                extra.append(f"log of the agent of {n}:\n" + "\n".join(log(n).read_text().splitlines()[-12:]))
            extra += node_report(k, nodes)
            raise type(e)(f"{e}\n" + "\n".join(extra)) from None

    def _one(tag, victim, trigger):
        name = f"rs-{tag}"
        pvc = {"apiVersion": "v1", "kind": "PersistentVolumeClaim",
               "metadata": {"name": name, "namespace": NS, "annotations": {f"{GROUP}/size": "400Mi"}},
               "spec": {"accessModes": ["ReadWriteOncePod"], "storageClassName": PINNED,
                        "resources": {"requests": {"storage": "1Gi"}}}}
        pa = lambda key: k.get("-n", NS, "pvc", name)["metadata"].get("annotations", {}).get(f"{GROUP}/{key}")
        k.apply(pvc)
        k.apply(app_pod(f"{name}-1", name, ["sh", "-c", "head -c 300000000 /dev/urandom > /d/big; sha256sum /d/big > /d/sum; echo written; sleep 600"]))
        k.wait_for("data written", lambda: "written" in k.kc("-n", NS, "logs", f"{name}-1").stdout, timeout=180)
        src = k.get("-n", NS, "pod", f"{name}-1")["spec"]["nodeName"]
        dst = [n for n in nodes if n != src][-1]
        pv = k.get("-n", NS, "pvc", name)["spec"]["volumeName"]

        def on_target():
            """Bytes that the incoming directory on dst holds now: the file and the temporary files of rsync."""
            dirs = [x for x in k.kc("-n", NS, "exec", f"agent-{dst}", "--", "ls", BASE, check=False).stdout.split() if f"_{name}_" in x]
            if not dirs:
                return 0
            out = k.kc("-n", NS, "exec", f"agent-{dst}", "--", "ls", "-la", f"{BASE}/{dirs[0]}", check=False).stdout
            return sum(int(f[4]) for f in (line.split() for line in out.splitlines()) if len(f) >= 8 and f[0].startswith("-"))

        sessions = count(dst, "door: session")
        renamed = count(src, "volume renamed")
        pushed0 = count(src, "pushed a volume")
        final0 = count(src, "final=true")
        k.kc("-n", NS, "annotate", "pvc", name, f"{GROUP}/move-to={dst}", "--overwrite")
        who = dst if victim == "target" else src
        if trigger == "pass" and victim == "source":
            # The cut must leave so much that a second copy of the file does not fit in the quota (QUOTA - BIG is
            # 119 MB): the target holds between a half and four fifths of the file.
            k.wait_for("the target holds a part of the file", lambda: BIG // 2 < on_target() < BIG * 4 // 5, timeout=120, every=0.1)
        elif trigger == "pass":
            k.wait_for("a push has begun", lambda: count(dst, "door: session") > sessions, timeout=90, every=0.2)
        else:
            k.wait_for("the pass of the running pod is done", lambda: pa("move-state") == "ready-to-stop", timeout=180)
            k.kc("-n", NS, "delete", "pod", f"{name}-1", "--wait=true", "--timeout=90s")
            k.wait_for("the directory is renamed", lambda: count(src, "volume renamed") > renamed, timeout=120, every=0.2)
        failed_before = count(src, "push of a volume failed")
        pushed_before = count(src, "pushed a volume")
        final_before = count(src, "final=true")
        kill_agent(k, who, procs)
        if victim == "source" and trigger == "pass":
            left = on_target()
            print(f"  evidence {tag}: bytes of the file on the target after the kill: {left} of {BIG}", flush=True)
            assert QUOTA - BIG < left < BIG, (f"the kill left {left} of {BIG} bytes, not more than {QUOTA - BIG}: a second copy of the file "
                                              "would fit in the quota, the case proves nothing")
        start_agent(k, who, state["tmp"], procs)
        if victim == "target" and trigger == "pass":
            k.wait_for("the push that was cut shows as a failure", lambda: count(src, "push of a volume failed") > failed_before, timeout=60)
        if trigger == "pass":
            k.wait_for("the passes are done", lambda: pa("move-state") == "ready-to-stop", timeout=240)
            k.kc("-n", NS, "delete", "pod", f"{name}-1", "--wait=true", "--timeout=90s")
        k.wait_for("move done", lambda: pa("move-state") == "done", timeout=300, every=2)
        # What the kill cut, from the logs (printed, not asserted: the window is a race the test cannot force).
        print(f"  evidence {tag}: runs that failed after the kill: {count(src, 'push of a volume failed') - failed_before}; "
              f"runs finished before the kill: {pushed_before - pushed0}, of them last passes: {final_before - final0}; "
              f"last passes finished after the kill: {count(src, 'final=true') - final_before}", flush=True)
        k.wait_for("PVC Bound", lambda: k.get("-n", NS, "pvc", name)["status"].get("phase") == "Bound", timeout=60)
        assert k.get("pv", pv)["metadata"]["annotations"][f"{GROUP}/node"] == dst
        k.apply(app_pod(f"{name}-2", name, ["sh", "-c", "sha256sum -c /d/sum; wc -c < /d/big; sleep 600"]))
        k.wait_for("second pod running", lambda: k.get("-n", NS, "pod", f"{name}-2")["status"].get("phase") == "Running", timeout=150)
        got = k.wait_for("check printed", lambda: len(k.kc("-n", NS, "logs", f"{name}-2").stdout.split()) >= 3 and k.kc("-n", NS, "logs", f"{name}-2").stdout.split())
        assert got[:2] == ["/d/big:", "OK"] and got[2] == "300000000", f"the data is not whole after the restart: {got}"
        on_src = k.kc("-n", NS, "exec", f"agent-{src}", "--", "ls", BASE).stdout.split()
        assert any(x.endswith(".moved") for x in on_src), f"no rollback copy on {src}: {on_src}"
        k.kc("-n", NS, "delete", "pod", f"{name}-2", "--wait=true", "--timeout=90s")
        k.kc("-n", NS, "annotate", "pvc", name, f"{GROUP}/move-confirm=true", "--overwrite")
        k.kc("-n", NS, "delete", "pvc", name, "--wait=true", "--timeout=90s")
        k.wait_for("PV gone", lambda: k.kc("get", "pv", pv, check=False).returncode != 0, timeout=90)

    for tag, victim, trigger, what in (
            ("t-pass", "target", "pass", "the agent of the target node is killed while a pass is being received"),
            ("s-pass", "source", "pass", "the agent of the source node is killed while it sends a pass"),
            ("s-final", "source", "final", "the agent of the source node is killed after it renamed the directory"),
            ("t-final", "target", "final", "the agent of the target node is killed when the last pass begins")):
        rep.case(f"move: {what}; the move still ends with the whole data", lambda t=tag, v=victim, g=trigger: one(t, v, g))


def rollback_scenarios(k, nodes, rep, state):
    """The end of the rollback copy by time (SPEC 5.5 step 5, 6.5): a real move; the classes of the test have
    rollbackTTL=10m and orphanTTL=10m (the agent wants the same parameters in every class it serves). The old directory (<dir>.moved) must stay for rollbackTTL after the move, then the
    provisioner takes moved-from off the PV, then the old node counts the directory as an orphan and removes it
    after orphanTTL. The test does not touch move-confirm."""
    pvc = {"apiVersion": "v1", "kind": "PersistentVolumeClaim",
           "metadata": {"name": "rb", "namespace": NS, "annotations": {f"{GROUP}/size": "8Mi"}},
           "spec": {"accessModes": ["ReadWriteOncePod"], "storageClassName": PINNED,
                    "resources": {"requests": {"storage": "1Gi"}}}}
    rb = {}
    pv_ann = lambda key: k.get("pv", rb["pv"])["metadata"].get("annotations", {}).get(f"{GROUP}/{key}")
    on_old = lambda: k.kc("-n", NS, "exec", f"agent-{rb['node']}", "--", "ls", BASE).stdout.split()
    now = lambda: time.time()

    def moved():
        k.apply(pvc)
        k.apply(app_pod("rb-1", "rb", ["sh", "-c", "echo kept > /d/f; sleep 600"]))
        k.wait_for("rb-1 running", lambda: k.get("-n", NS, "pod", "rb-1")["status"].get("phase") == "Running", timeout=150)
        rb["node"] = k.get("-n", NS, "pod", "rb-1")["spec"]["nodeName"]
        rb["other"] = [n for n in nodes if n != rb["node"]][0]
        rb["pv"] = k.get("-n", NS, "pvc", "rb")["spec"]["volumeName"]
        rb["dir"] = k.get("pv", rb["pv"])["spec"]["local"]["path"].rsplit("/", 1)[1]
        k.kc("-n", NS, "annotate", "pvc", "rb", f"{GROUP}/move-to={rb['other']}", "--overwrite")
        k.wait_for("ready-to-stop", lambda: k.get("-n", NS, "pvc", "rb")["metadata"].get("annotations", {}).get(f"{GROUP}/move-state") == "ready-to-stop", timeout=120)
        k.kc("-n", NS, "delete", "pod", "rb-1", "--wait=true", "--timeout=90s")
        k.wait_for("done", lambda: k.get("-n", NS, "pvc", "rb")["metadata"].get("annotations", {}).get(f"{GROUP}/move-state") == "done", timeout=180)
        at = pv_ann("moved-at")
        assert at and pv_ann("moved-from"), (at, pv_ann("moved-from"))
        rb["at"] = datetime.datetime.fromisoformat(at.replace("Z", "+00:00")).timestamp()
        assert f"{rb['dir']}.moved" in on_old(), on_old()
        print(f"      moved-at {at}; the test waits for rollbackTTL (10m) and then orphanTTL (10m)", flush=True)
    rep.case("rollback: a real move on a class with rollbackTTL=10m", moved)

    def kept_before_ttl():
        # Well before the end of rollbackTTL: still held by the PV, nothing counted as an orphan.
        k.wait_for("about 7 minutes after the move", lambda: now() - rb["at"] >= 420, timeout=500, every=10)
        assert pv_ann("moved-from"), "moved-from went before rollbackTTL"
        assert f"{rb['dir']}.moved" in on_old(), "the rollback copy went before rollbackTTL"
        assert metric(metrics_of(k, rb["node"]), "xfsprovisioner_orphan_dirs") in (None, 0.0), "the copy is counted as an orphan while the PV holds it"
    rep.case("rollback: before rollbackTTL the PV holds moved-from and the old directory is there", kept_before_ttl)

    def moved_from_dropped():
        k.wait_for("moved-from dropped by the provisioner", lambda: pv_ann("moved-from") is None, timeout=420, every=10)
        late = now() - rb["at"]
        assert 600 <= late < 600 + 150, f"moved-from was dropped {late:.0f} s after the move; rollbackTTL is 600 s"
        assert pv_ann("moved-at") is None, "moved-at is left"
        print(f"      moved-from dropped {late:.0f} s after the move", flush=True)
        rb["dropped"] = now()
        assert f"{rb['dir']}.moved" in on_old(), "the directory must stay until orphanTTL"
    rep.case("rollback: the provisioner takes moved-from off after rollbackTTL, the directory stays", moved_from_dropped)

    def orphan_counted_then_removed():
        k.wait_for("the old node counts an orphan", lambda: metric(metrics_of(k, rb["node"]), "xfsprovisioner_orphan_dirs") == 1.0, timeout=120, every=5)
        k.wait_for("about 8 minutes after moved-from went", lambda: now() - rb["dropped"] >= 480, timeout=500, every=10)
        assert f"{rb['dir']}.moved" in on_old(), "the directory was removed before orphanTTL"
        k.wait_for("the old directory removed", lambda: f"{rb['dir']}.moved" not in on_old(), timeout=420, every=10)
        gone = now() - rb["dropped"]
        assert 600 <= gone < 600 + 150, f"removed {gone:.0f} s after moved-from went; orphanTTL is 600 s"
        print(f"      the old directory removed {gone:.0f} s after moved-from went", flush=True)
        left = k.kc("-n", NS, "exec", f"agent-{rb['other']}", "--", "ls", BASE).stdout.split()
        assert any(x.startswith("xfsp-e2e_rb_") for x in left), f"the data on the new node is gone: {left}"
    rep.case("rollback: the old node removes the directory after orphanTTL; the data on the new node stays", orphan_counted_then_removed)

    def whole():
        k.apply(app_pod("rb-2", "rb", ["sh", "-c", "cat /d/f; sleep 600"]))
        k.wait_for("rb-2 running", lambda: k.get("-n", NS, "pod", "rb-2")["status"].get("phase") == "Running", timeout=150)
        assert k.get("-n", NS, "pod", "rb-2")["spec"]["nodeName"] == rb["other"]
        assert k.wait_for("rb-2 output", lambda: k.kc("-n", NS, "logs", "rb-2").stdout.split()) == ["kept"]
        k.kc("-n", NS, "delete", "pod", "rb-2", "--wait=true", "--timeout=90s")
        k.kc("-n", NS, "delete", "pvc", "rb", "--wait=true", "--timeout=60s")
    rep.case("rollback: the volume works on the new node after the old copy is gone", whole)


def orphan_counted(k, nodes):
    def seen():
        return metric(metrics_of(k, nodes[0]), "xfsprovisioner_orphan_dirs") == 1.0
    k.wait_for("orphan_dirs == 1", seen, timeout=60, every=3)


def teardown(k, nodes, procs):
    for p in procs:
        p.terminate()
    # Directories on the hosts, from the agent pods that are still there.
    for n in nodes:
        k.kc("-n", NS, "exec", f"agent-{n}", "--", "rm", "-rf", BASE, check=False)
    out = k.kc("get", "pv", "-o", "json", check=False)
    try:
        for pv in json.loads(out.stdout)["items"]:
            if pv["spec"].get("storageClassName") in (CLASS, PINNED):
                k.kc("delete", "pv", pv["metadata"]["name"], "--wait=false", check=False)
    except ValueError:
        pass
    # The programs run inside the pods and kubectl exec does not stop them:
    # delete the pods first, or an agent puts the label back.
    k.kc("-n", NS, "delete", "pod", "--all", "--wait=true", "--timeout=90s", check=False)
    for n in nodes:
        k.kc("label", "node", n, f"{GROUP}/ready-", check=False)
    k.kc("delete", "storageclass", CLASS, PINNED, "--wait=false", check=False)
    k.kc("delete", "clusterrolebinding", NS, check=False)
    k.kc("delete", "clusterrole", NS, check=False)
    k.kc("delete", "namespace", NS, "--wait=false", check=False)


if __name__ == "__main__":
    main()
