#!/usr/bin/env python3
"""Run the file system tests on a real XFS volume of a Talos node.

Builds the test binaries (static), starts a privileged pod on one node with the
user volume mounted from the host, copies the binaries in, runs them with
XFSP_TEST_BASE set, and writes JUnit XML. Removes the pod and the namespace at
the end, also after a failure. Needs kubectl and a Go toolchain.

    tools/cluster_fs_test.py --context admin@home --node talos-worker-1
"""
import argparse
import json
import os
import pathlib
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET

ROOT = pathlib.Path(__file__).resolve().parent.parent
NS = "xfsp-fs-test"
PACKAGES = ["./internal/volume", "./internal/preflight"]


def run(cmd, **kw):
    """Run a program with an argument list, never through a shell."""
    return subprocess.run(cmd, check=False, text=True, **kw)


def kubectl(ctx, *args, **kw):
    return run(["kubectl", "--context", ctx, *args], **kw)


def build(outdir):
    bins = []
    for pkg in PACKAGES:
        name = pkg.strip("./").replace("/", "_") + ".test"
        env = {"CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": "amd64", "GOFLAGS": "-mod=mod"}
        r = run(["go", "test", "-c", "-buildvcs=false", "-o", str(outdir / name), pkg],
                cwd=ROOT, env={**os.environ, **env}, capture_output=True)
        if r.returncode != 0:
            sys.exit(f"build of {pkg} failed:\n{r.stderr}")
        bins.append(name)
    r = run(["go", "build", "-buildvcs=false", "-o", str(outdir / "agent"), "./cmd/agent"],
            cwd=ROOT, env={**os.environ, "CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": "amd64", "GOFLAGS": "-mod=mod"},
            capture_output=True)
    if r.returncode != 0:
        sys.exit(f"build of the agent failed:\n{r.stderr}")
    return bins


def pod_manifest(node, host_path):
    return {
        "apiVersion": "v1", "kind": "Pod",
        "metadata": {"name": "fs-test", "namespace": NS},
        "spec": {
            "nodeName": node, "restartPolicy": "Never",
            "containers": [{
                "name": "c", "image": "busybox:1.36",
                "securityContext": {"privileged": True},
                "command": ["sleep", "3600"],
                "volumeMounts": [{"name": "data", "mountPath": "/data"}],
            }],
            "volumes": [{"name": "data", "hostPath": {"path": host_path, "type": "Directory"}}],
        },
    }


def junit_from_events(pkg, lines, out):
    """Turn `-test.v=test2json` events into one JUnit file."""
    tests, outputs, status = {}, {}, {}
    for line in lines:
        line = line.strip()
        if not line.startswith("{"):
            continue
        try:
            ev = json.loads(line)
        except ValueError:
            continue
        t = ev.get("Test")
        if not t:
            continue
        a = ev.get("Action")
        if a == "output":
            outputs.setdefault(t, []).append(ev.get("Output", ""))
        elif a in ("pass", "fail", "skip"):
            status[t] = a
            tests[t] = ev.get("Elapsed", 0)
    suite = ET.Element("testsuite", name=pkg, tests=str(len(status)),
                       failures=str(sum(1 for s in status.values() if s == "fail")),
                       skipped=str(sum(1 for s in status.values() if s == "skip")))
    for t, s in sorted(status.items()):
        tc = ET.SubElement(suite, "testcase", classname=pkg, name=t, time=str(tests[t]))
        text = "".join(outputs.get(t, []))
        if s == "fail":
            ET.SubElement(tc, "failure", message="failed").text = text
        elif s == "skip":
            ET.SubElement(tc, "skipped", message=text.strip()[-300:])
    root = ET.Element("testsuites")
    root.append(suite)
    ET.ElementTree(root).write(out, encoding="utf-8", xml_declaration=True)
    return suite


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--context", required=True)
    ap.add_argument("--node", required=True)
    ap.add_argument("--host-path", default="/var/mnt/logs")
    ap.add_argument("--results", default=str(ROOT / "results"))
    a = ap.parse_args()
    results = pathlib.Path(a.results)
    results.mkdir(parents=True, exist_ok=True)
    ctx = a.context
    failed = False
    with tempfile.TemporaryDirectory() as tmp:
        tmp = pathlib.Path(tmp)
        bins = build(tmp)
        try:
            ns = {"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": NS, "labels": {
                "pod-security.kubernetes.io/enforce": "privileged"}}}
            for m in (ns, pod_manifest(a.node, a.host_path)):
                r = kubectl(ctx, "apply", "-f", "-", input=json.dumps(m), capture_output=True)
                if r.returncode != 0:
                    sys.exit(f"apply failed: {r.stderr}")
            r = kubectl(ctx, "-n", NS, "wait", "--for=condition=Ready", "pod/fs-test",
                        "--timeout=120s", capture_output=True)
            if r.returncode != 0:
                sys.exit(f"pod not ready: {r.stdout}{r.stderr}")
            for b in bins:
                r = kubectl(ctx, "-n", NS, "cp", "--", str(tmp / b), f"fs-test:/tmp/{b}", capture_output=True)
                if r.returncode != 0:
                    sys.exit(f"copy of {b} failed: {r.stderr}")
                kubectl(ctx, "-n", NS, "exec", "fs-test", "--", "chmod", "+x", f"/tmp/{b}")
            for b in bins:
                r = kubectl(ctx, "-n", NS, "exec", "fs-test", "--", "env", "XFSP_TEST_BASE=/data",
                            f"/tmp/{b}", "-test.v=test2json", "-test.count=1", capture_output=True)
                pkg = b.removesuffix(".test")
                # The binary prints the text form of -test.v=test2json; go's
                # own tool turns it into events.
                j = run(["go", "tool", "test2json", "-p", pkg], input=r.stdout, capture_output=True)
                suite = junit_from_events(pkg, j.stdout.splitlines(), results / f"{pkg}.xml")
                print(f"{pkg}: {suite.get('tests')} tests, {suite.get('failures')} failed, "
                      f"{suite.get('skipped')} skipped (exit code {r.returncode})")
                if r.returncode != 0 or suite.get("failures") != "0" or suite.get("tests") == "0":
                    failed = True
                    print(r.stdout[-3000:], r.stderr[-1500:])
            # The agent's own one-shot check: ready on the volume, not ready on
            # the container's own file system.
            for name in ("agent",):
                kubectl(ctx, "-n", NS, "cp", "--", str(tmp / name), f"fs-test:/tmp/{name}", capture_output=True)
                kubectl(ctx, "-n", NS, "exec", "fs-test", "--", "chmod", "+x", f"/tmp/{name}")
            good = kubectl(ctx, "-n", NS, "exec", "fs-test", "--", "/tmp/agent", "--once", "--base-path", "/data",
                           "--expected-mountpoint", "/data", capture_output=True)
            bad = kubectl(ctx, "-n", NS, "exec", "fs-test", "--", "/tmp/agent", "--once", "--base-path", "/tmp",
                          capture_output=True)
            print("agent --once on the volume: exit", good.returncode, (good.stderr or "").strip()[-300:])
            print("agent --once on /tmp:       exit", bad.returncode, (bad.stderr or "").strip()[-300:])
            if good.returncode != 0 or bad.returncode == 0 or "not_xfs" not in (bad.stderr or ""):
                failed = True
        finally:
            kubectl(ctx, "delete", "namespace", NS, "--wait=false", capture_output=True)
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
