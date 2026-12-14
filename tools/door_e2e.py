#!/usr/bin/env python3
"""Cluster test of the door (SPEC 6.9): rsync from a pod on one node to the door of a pod on another.

Runs privileged busybox pods in the namespace xfsp-door (binaries are copied in with kubectl cp):
the real agent binary as the remote shell (`agent rsh`), the static rsync of the agent image, and
tools/doorcheck as the door with a fixed policy. The data lives in hostPath directories on the
XFS volume of the workers. Everything it makes is removed at the end. Results: JUnit XML.

    tools/door_e2e.py --context admin@home --workers talos-worker-1,talos-worker-2
"""
import argparse
import hashlib
import json
import os
import pathlib
import subprocess
import sys
import tempfile
import time

from cluster_e2e import Cluster, Report, run

ROOT = pathlib.Path(__file__).resolve().parent.parent
NS = "xfsp-door"
AUD = "xfsprovisioner-move"
MOUNT = "/var/mnt/logs"  # the XFS volume of the workers, mounted into the pods at /logs
SRC, DST = "/logs/door-e2e/src", "/logs/door-e2e/dst"


def build(tmp):
    env = {**os.environ, "CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": "amd64", "GOFLAGS": "-mod=mod"}
    for out, pkg in (("agent", "./cmd/agent"), ("doorcheck", "./tools/doorcheck")):
        r = run(["go", "build", "-buildvcs=false", "-o", str(tmp / out), pkg], cwd=ROOT, env=env, capture_output=True)
        if r.returncode:
            sys.exit(f"build of {out} failed:\n{r.stderr}")
    # The rsync is the one of the image: build the image and take the file out of it.
    r = run(["docker", "build", "-q", "-f", "Dockerfile.agent", "-t", "xfsp-door-e2e", "."], cwd=ROOT, capture_output=True)
    if r.returncode:
        sys.exit(f"build of the agent image failed:\n{r.stderr}")
    cid = run(["docker", "create", "xfsp-door-e2e"], capture_output=True).stdout.strip()
    try:
        r = run(["docker", "cp", f"{cid}:/usr/bin/rsync", str(tmp / "rsync")], capture_output=True)
        if r.returncode:
            sys.exit(f"docker cp failed:\n{r.stderr}")
    finally:
        run(["docker", "rm", cid], capture_output=True)


def pod(name, node, token=False):
    spec = {"restartPolicy": "Never", "nodeName": node, "serviceAccountName": "door",
            "containers": [{"name": "c", "image": "busybox:1.36", "command": ["sleep", "3600"],
                            "securityContext": {"privileged": True},
                            "volumeMounts": [{"name": "d", "mountPath": "/logs"}]}],
            "volumes": [{"name": "d", "hostPath": {"path": MOUNT, "type": "Directory"}}]}
    if token:
        spec["containers"][0]["volumeMounts"].append({"name": "t", "mountPath": "/t"})
        spec["volumes"].append({"name": "t", "projected": {"sources": [
            {"serviceAccountToken": {"path": "token", "audience": AUD, "expirationSeconds": 3600}}]}})
    return {"apiVersion": "v1", "kind": "Pod", "metadata": {"name": name, "namespace": NS}, "spec": spec}


class Door:
    """A doorcheck process in the target pod."""
    def __init__(self, k, tmp, name, port, expect_node):
        self.k, self.port = k, port
        self.log = open(tmp / f"{name}.log", "w")
        self.proc = subprocess.Popen(
            ["kubectl", "--context", k.ctx, "-n", NS, "exec", "target", "--", "/tmp/doorcheck",
             f"--listen=:{port}", f"--incoming={DST}", f"--expect-node={expect_node}"],
            stdout=subprocess.PIPE, stderr=self.log, text=True)
        first = self.proc.stdout.readline().split()
        if len(first) != 2 or first[0] != "FINGERPRINT":
            raise RuntimeError(f"the door did not start: {first}")
        self.pin = first[1]
        self.logfile = self.log.name

    def stop(self):
        self.proc.terminate()
        self.proc.wait(timeout=20)
        self.log.close()


def listing(k, pod_name, path):
    out = k.kc("-n", NS, "exec", pod_name, "--", "/tmp/rsync", "-a", "--list-only", f"{path}/").stdout
    rows = sorted(" ".join(l.split()[0:2] + l.split()[4:]) for l in out.splitlines() if l.strip())
    return hashlib.sha256("\n".join(rows).encode()).hexdigest()[:16], rows


def push(k, door, target_ip, *extra, timeout=120, check=True):
    return k.kc("-n", NS, "exec", "source", "--", "env", f"XFSP_DOOR_ADDR={target_ip}:{door.port}",
                f"XFSP_DOOR_PIN={door.pin}", "XFSP_DOOR_TOKEN_FILE=/t/token", "XFSP_DOOR_VOLUME=pvc-door-e2e",
                "/tmp/rsync", "-aHAX", "--numeric-ids", "--delete", "--stats", "-e", "/tmp/agent rsh", *extra,
                f"{SRC}/", "node::move/", check=check)


def scenarios(k, nodes, tmp, rep):
    src, dst = nodes[0], nodes[1]
    state = {}

    def setup():
        k.apply(
            {"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": NS, "labels": {"pod-security.kubernetes.io/enforce": "privileged"}}},
            {"apiVersion": "v1", "kind": "ServiceAccount", "metadata": {"name": "door", "namespace": NS}},
            {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole", "metadata": {"name": NS},
             "rules": [{"apiGroups": ["authentication.k8s.io"], "resources": ["tokenreviews"], "verbs": ["create"]}]},
            {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding", "metadata": {"name": NS},
             "roleRef": {"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": NS},
             "subjects": [{"kind": "ServiceAccount", "name": "door", "namespace": NS}]},
            pod("target", dst), pod("source", src, token=True))
        for p in ("target", "source"):
            k.kc("-n", NS, "wait", "--for=condition=Ready", f"pod/{p}", "--timeout=120s")
            for f in ("agent", "rsync", "doorcheck"):
                k.kc("-n", NS, "cp", "--", str(tmp / f), f"{p}:/tmp/{f}")
            k.kc("-n", NS, "exec", p, "--", "chmod", "+x", "/tmp/agent", "/tmp/rsync", "/tmp/doorcheck")
        state["ip"] = k.get("-n", NS, "pod", "target")["status"]["podIP"]
        state["door"] = Door(k, tmp, "door", 8443, src)
        # A tree with what a library lost: a hard link, owner, a link out of the tree, a FIFO, a sparse file, odd names.
        k.kc("-n", NS, "exec", "target", "--", "mkdir", "-p", DST)
        k.kc("-n", NS, "exec", "source", "--", "sh", "-c",
             f"mkdir -p {SRC} && cd {SRC} && rm -rf ./* ./-dash && mkdir a && head -c 3000000 /dev/urandom > a/f && ln a/f a/hard && "
             "ln -s /etc evil && ln -s ../../../etc evil2 && chown 1234:5678 a/f && mkfifo fifo && echo hi > ./-dash && "
             "head -c 30000000 /dev/zero > zeros && touch 'sp ace'")
    rep.case("door: the pods, the tree and the door are set up", setup)
    if rep.failed:
        return

    def copy_and_compare():
        out = push(k, state["door"], state["ip"]).stdout
        assert "Total transferred file size: 0 bytes" not in out, out
        a, rows_a = listing(k, "source", SRC)
        b, rows_b = listing(k, "target", DST)
        assert a == b, f"the listings differ:\nsource {rows_a}\ntarget {rows_b}"
        ino = k.kc("-n", NS, "exec", "target", "--", "stat", "-c", "%i %u:%g", f"{DST}/a/f", f"{DST}/a/hard").stdout.split("\n")
        assert ino[0].split()[0] == ino[1].split()[0], f"the hard link is lost: {ino}"
        assert ino[0].split()[1] == "1234:5678", f"the owner is lost: {ino}"
        assert k.kc("-n", NS, "exec", "target", "--", "readlink", f"{DST}/evil").stdout.strip() == "/etc"
        mark = k.kc("-n", NS, "exec", "target", "--", "ls", "/etc/a", "/etc/zeros", check=False)
        assert mark.returncode != 0, "something was written to /etc of the target"
    rep.case("door: a tree arrives intact through the door (hard link, owner, links, FIFO, sparse)", copy_and_compare)

    def second_pass_is_small():
        out = push(k, state["door"], state["ip"]).stdout
        assert "Total transferred file size: 0 bytes" in out, out
    rep.case("door: a second pass sends nothing", second_pass_is_small)

    def refused_for_another_node():
        d = Door(k, tmp, "door-other", 8444, dst)  # expects the sender on the target's own node: ours is on another
        try:
            r = push(k, d, state["ip"], check=False)
            assert r.returncode != 0, "rsync succeeded against a door that expects another node"
            time.sleep(1)
            log = pathlib.Path(d.logfile).read_text()
            assert "sender not allowed" in log, f"the door did not log the refusal:\n{log}"
        finally:
            d.stop()
    rep.case("door: a sender from the wrong node is refused and the door says why", refused_for_another_node)

    def wrong_pin():
        class Wrong:
            port, pin = state["door"].port, "0" * 64
        r = push(k, Wrong, state["ip"], check=False)
        assert r.returncode != 0, "rsync succeeded with a wrong pin"
        assert "not the pinned one" in r.stderr, r.stderr
    rep.case("door: a wrong certificate fingerprint is refused by the client", wrong_pin)

    def killed_sender_frees_the_module():
        k.kc("-n", NS, "exec", "source", "--", "sh", "-c", f"head -c 100000000 /dev/urandom > {SRC}/big")
        k.kc("-n", NS, "exec", "source", "--", "timeout", "-s", "KILL", "3", "env", f"XFSP_DOOR_ADDR={state['ip']}:8443",
             f"XFSP_DOOR_PIN={state['door'].pin}", "XFSP_DOOR_TOKEN_FILE=/t/token", "XFSP_DOOR_VOLUME=pvc-door-e2e", "/tmp/rsync", "-aHAX",
             "--numeric-ids", "--bwlimit=5000", "-e", "/tmp/agent rsh", f"{SRC}/", "node::move/", check=False)
        t0 = time.time()
        k.wait_for("the next session", lambda: push(k, state["door"], state["ip"], check=False).returncode == 0, timeout=40, every=2)
        a, _ = listing(k, "source", SRC)
        b, _ = listing(k, "target", DST)
        assert a == b, "the listings differ after the resumed run"
    rep.case("door: a sender killed in the middle does not block the next session; the next pass completes", killed_sender_frees_the_module)

    state["door"].stop()


def teardown(k, tmp):
    for p in ("target", "source"):
        k.kc("-n", NS, "exec", p, "--", "rm", "-rf", "/logs/door-e2e", check=False)
    k.kc("delete", "ns", NS, "--wait=true", "--timeout=120s", check=False)
    k.kc("delete", "clusterrole,clusterrolebinding", NS, check=False)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--context", required=True)
    ap.add_argument("--workers", required=True, help="two node names: the source and the target")
    ap.add_argument("--results", default=str(ROOT / "results"))
    a = ap.parse_args()
    nodes = a.workers.split(",")
    if len(nodes) < 2:
        sys.exit("--workers needs two nodes")
    k, rep = Cluster(a.context), Report()
    results = pathlib.Path(a.results)
    results.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory() as tmp:
        tmp = pathlib.Path(tmp)
        build(tmp)
        try:
            scenarios(k, nodes, tmp, rep)
        finally:
            teardown(k, tmp)
    rep.write(results / "door_e2e.xml")
    print(f"{len(rep.cases)} cases, {sum(1 for c in rep.cases if c[2])} failed")
    sys.exit(1 if rep.failed else 0)


if __name__ == "__main__":
    main()
