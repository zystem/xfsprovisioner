"""Log tests on the node-scratch volumes: pods write numbered log lines to files on the volumes,
fluent-bit (DaemonSet) ships them to VictoriaLogs, and after every kind of trouble (killed, OOM,
evicted, moved, fluent-bit down, VictoriaLogs down, quota) everything that reached the disk must be
in VictoriaLogs. Results go to results/logtest.xml (JUnit); the exit code is the verdict.

  python3 tests/logtest/logtest.py setup           # namespace is made by helmfile; this applies the manifests
  python3 tests/logtest/logtest.py run [name ...]  # scenarios, all when none named
  python3 tests/logtest/logtest.py teardown

No shell is used: kubectl is started with an argument list.
"""
import json
import pathlib
import subprocess
import sys
import time
import xml.etree.ElementTree as ET

HERE = pathlib.Path(__file__).resolve().parent
CTX = "admin@home"
NS = "xfs-logtest"
VL = f"http://vl-test-victoria-logs-single-server.{NS}.svc:9428"
GENS = {"steady": 3, "burst": 1, "oom": 1, "evict": 1, "mover": 1}
WORKERS = ["talos-worker-1", "talos-worker-2", "talos-worker-3"]


def kubectl(*args, input=None, check=True, timeout=300):
    p = subprocess.run(["kubectl", "--context", CTX, *args], input=input, capture_output=True, text=True, timeout=timeout)
    if check and p.returncode != 0:
        raise RuntimeError(f"kubectl {' '.join(args)}: {p.stderr.strip()}")
    return p.stdout


def nsk(*args, **kw):
    return kubectl("-n", NS, *args, **kw)


def log(msg):
    print(time.strftime("%H:%M:%S"), msg, flush=True)


def setup():
    cm = kubectl("-n", NS, "create", "configmap", "scripts", f"--from-file={HERE/'generator.py'}",
                 f"--from-file={HERE/'verify.py'}", "--dry-run=client", "-o", "yaml")
    kubectl("apply", "-f", "-", input=cm)
    kubectl("apply", "-f", str(HERE / "manifests.yaml"))
    for name in GENS:
        wait_ready(name, GENS[name])
    nsk("rollout", "status", "ds/verifier", "--timeout=300s")
    log("setup done")


def teardown():
    kubectl("delete", "-f", str(HERE / "manifests.yaml"), "--wait=true", check=False)
    for name in GENS:
        nsk("delete", "pvc", f"data-{name}-0", f"data-{name}-1", f"data-{name}-2", "--ignore-not-found", "--wait=true", check=False)
    nsk("delete", "configmap", "scripts", check=False)


def pods(app):
    data = json.loads(nsk("get", "pods", "-l", f"app={app}", "-o", "json"))
    return data["items"]


def wait_ready(name, n, timeout=300):
    end = time.time() + timeout
    while time.time() < end:
        ready = [p for p in pods(name) if any(c["type"] == "Ready" and c["status"] == "True" for c in p["status"].get("conditions", []))
                 and p["status"].get("phase") == "Running" and "deletionTimestamp" not in p["metadata"]]
        if len(ready) >= n:
            return
        time.sleep(3)
    raise RuntimeError(f"{name}: {n} pods not ready in {timeout}s")


def scale(name, n):
    nsk("scale", f"sts/{name}", f"--replicas={n}")
    if n == 0:
        end = time.time() + 180
        while pods(name) and time.time() < end:
            time.sleep(2)
    else:
        wait_ready(name, n, 300)


def quiesce():
    for name in GENS:
        nsk("scale", f"sts/{name}", "--replicas=0")
    end = time.time() + 240
    while time.time() < end and any(pods(n) for n in GENS):
        time.sleep(2)


def resume():
    for name, n in GENS.items():
        nsk("scale", f"sts/{name}", f"--replicas={n}")
    for name, n in GENS.items():
        wait_ready(name, n, 300)


def verifier_pods():
    return {p["spec"]["nodeName"]: p["metadata"]["name"] for p in pods("verifier") if p["status"].get("phase") == "Running"}


WINDOWS = []  # (start, end) epoch seconds in which a kill -9 of VictoriaLogs may have dropped lines


def verify_node(node):
    pod = verifier_pods()[node]
    args = []
    for lo, hi in WINDOWS:
        args += ["--window", f"{lo},{hi}"]
    out = nsk("exec", pod, "--", "python", "/scripts/verify.py", "--vl", VL, "--root", "/scratch", "--node", node, *args, timeout=180)
    return json.loads(out)


def verify_all(timeout=240, require_series=1):
    """Generators must be stopped (quiesce). Waits until every node shows ok for every series."""
    end = time.time() + timeout
    last = {}
    while True:
        bad = []
        last = {}
        for node in WORKERS:
            r = verify_node(node)
            last[node] = r["series"]
            for key, e in r["series"].items():
                if e["verdict"] not in ("ok", "not_on_disk"):
                    bad.append((node, key, e))
        total = sum(len(s) for s in last.values())
        if not bad and total >= require_series:
            return last
        if time.time() > end:
            raise AssertionError(f"not converged in {timeout}s; series={total}; bad={json.dumps(bad[:5])}")
        time.sleep(10)


def summary(res):
    n = sum(len(s) for s in res.values())
    lines = sum(e.get("disk", 0) for s in res.values() for e in s.values())
    dup = sum(e.get("vl_total", 0) - e.get("vl_unique", 0) for s in res.values() for e in s.values())
    win = sum(e.get("window_lost", 0) for s in res.values() for e in s.values())
    return (f"{n} series, {lines} lines on disk, all in VictoriaLogs, {dup} duplicate lines, "
            f"{win} lines dropped by kill -9 of VictoriaLogs (inside the known windows)")


# --- scenarios: every one ends with quiesce, verify and resume -------------------------------

def sc_baseline():
    time.sleep(60)


def sc_kill9():
    for app in ("steady", "burst"):
        for p in pods(app):
            nsk("delete", "pod", p["metadata"]["name"], "--grace-period=0", "--force", check=False)
    time.sleep(30)
    for app in ("steady", "burst"):
        wait_ready(app, GENS[app])
    time.sleep(20)


def sc_oom():
    end = time.time() + 400
    while time.time() < end:
        for p in pods("oom"):
            for cs in p["status"].get("containerStatuses", []):
                last = (cs.get("lastState") or {}).get("terminated") or {}
                if last.get("reason") == "OOMKilled" and cs["restartCount"] >= 3:
                    return
        time.sleep(10)
    raise AssertionError("the oom pod was not OOMKilled three times in 400s")


def sc_evict_kubelet():
    end = time.time() + 400
    while time.time() < end:
        out = nsk("get", "events", "--field-selector", "reason=Evicted", "-o", "json")
        ev = [e for e in json.loads(out)["items"] if e["involvedObject"]["name"].startswith("evict-")]
        if ev:
            log(f"evicted by the kubelet: {ev[0]['message'][:120]}")
            return
        time.sleep(10)
    raise AssertionError("the kubelet did not evict the evict pod in 400s")


def sc_evict_api():
    for p in pods("steady"):
        body = json.dumps({"apiVersion": "policy/v1", "kind": "Eviction", "metadata": {"name": p["metadata"]["name"], "namespace": NS}})
        kubectl("create", "--raw", f"/api/v1/namespaces/{NS}/pods/{p['metadata']['name']}/eviction", "-f", "-", input=body)
    time.sleep(30)
    wait_ready("steady", GENS["steady"])
    time.sleep(20)


def sc_fluentbit_restart():
    for p in pods_by_label("app.kubernetes.io/name=fluent-bit"):
        nsk("delete", "pod", p["metadata"]["name"], "--grace-period=0", "--force", check=False)
    time.sleep(15)
    wait_ds("fluent-bit")
    time.sleep(20)


def pods_by_label(sel):
    return json.loads(nsk("get", "pods", "-l", sel, "-o", "json"))["items"]


def wait_ds(name, timeout=300):
    nsk("rollout", "status", f"ds/{name}", f"--timeout={timeout}s")


def sc_fluentbit_down():
    nsk("patch", "ds/fluent-bit", "-p", '{"spec":{"template":{"spec":{"nodeSelector":{"no-such":"node"}}}}}')
    time.sleep(120)  # the generators write for two minutes with nobody reading
    nsk("patch", "ds/fluent-bit", "-p", '{"spec":{"template":{"spec":{"nodeSelector":null}}}}')
    wait_ds("fluent-bit")


def sc_vl_down():
    nsk("scale", "sts/vl-test-victoria-logs-single-server", "--replicas=0")
    time.sleep(90)
    nsk("scale", "sts/vl-test-victoria-logs-single-server", "--replicas=1")
    nsk("rollout", "status", "sts/vl-test-victoria-logs-single-server", "--timeout=300s")
    time.sleep(20)


VL_FLUSH_SECONDS = 10  # VictoriaLogs flushes its in-memory parts every few seconds; a kill -9 loses what is younger


def sc_vl_killed():
    # The time of the cluster, not of this machine: the generators stamp their lines with the node clock.
    killed = float(nsk("exec", next(iter(verifier_pods().values())), "--", "date", "+%s.%N").strip())
    for p in pods_by_label("app=server"):
        nsk("delete", "pod", p["metadata"]["name"], "--grace-period=0", "--force", check=False)
    # A force delete returns at once, but the kubelet needs a few seconds to kill the old process, which
    # keeps taking data until then.
    WINDOWS.append((killed - VL_FLUSH_SECONDS, killed + VL_FLUSH_SECONDS))
    time.sleep(20)
    nsk("rollout", "status", "sts/vl-test-victoria-logs-single-server", "--timeout=300s")
    time.sleep(20)


def sc_agent_restart():
    kubectl("-n", "xfsprovisioner", "delete", "pod", "-l", "app.kubernetes.io/component=agent", "--grace-period=0", "--force", check=False)
    time.sleep(40)
    time.sleep(20)


def sc_quota():
    end = time.time() + 300
    while time.time() < end:
        out = nsk("logs", "burst-0", "--tail=200", check=False)
        if "quota: " in out:
            log("the burst pod reached its quota (EDQUOT) and keeps running")
            return
        time.sleep(5)
    raise AssertionError("the burst pod did not reach its quota in 300s")


SCENARIOS = [
    ("baseline", sc_baseline), ("kill9", sc_kill9), ("oom", sc_oom), ("evict_kubelet", sc_evict_kubelet),
    ("evict_api", sc_evict_api), ("fluentbit_restart", sc_fluentbit_restart), ("fluentbit_down", sc_fluentbit_down),
    ("vl_down", sc_vl_down), ("vl_killed", sc_vl_killed), ("agent_restart", sc_agent_restart), ("quota", sc_quota),
]


def sc_move():
    """The pod and its PVC are deleted and the pod starts on another node. What the old directory held must
    be in VictoriaLogs before the agent removes it (orphanTTL)."""
    quiesce()
    before = verify_all(require_series=1)
    old = next(((n, k, e) for n, s in before.items() for k, e in s.items() if k.startswith("mover-0/")), None)
    assert old, "the mover has no series on disk"
    node, key, entry = old
    nsk("delete", "pvc", "data-mover-0", "--wait=false")
    nsk("cordon", node)
    try:
        nsk("scale", "sts/mover", "--replicas=1")
        wait_ready("mover", 1, 300)
        new_node = pods("mover")[0]["spec"]["nodeName"]
        assert new_node != node, f"the pod stayed on {node}"
        log(f"mover moved {node} -> {new_node}")
        time.sleep(30)
        quiesce()
    finally:
        nsk("uncordon", node)
    r = verify_node(node)["series"].get(key)
    # the directory may be gone already (after orphanTTL); VictoriaLogs must have all of it
    uniq = r["vl_unique"] if r else None
    assert uniq == entry["disk"], f"{key}: {entry['disk']} lines were on the old volume, VictoriaLogs has {uniq}"
    return f"{entry['disk']} lines of the old volume are in VictoriaLogs after the move"


def run(names):
    cases = []
    todo = [(n, f) for n, f in SCENARIOS if not names or n in names]
    if not names or "move" in names:
        todo.append(("move", None))
    for name, fn in todo:
        t0 = time.time()
        log(f"== {name}")
        err = None
        note = ""
        try:
            if name == "move":
                note = sc_move()
            else:
                fn()
                quiesce()
                res = verify_all()
                note = summary(res)
        except Exception as e:  # noqa: BLE001 - every failure is a result
            err = str(e)
        finally:
            try:
                resume()
            except Exception as e:  # noqa: BLE001
                err = (err or "") + f" | resume failed: {e}"
        log(f"{name}: {'FAIL ' + err if err else 'ok: ' + note}")
        cases.append((name, time.time() - t0, err, note))
    write_xml(cases)
    return 1 if any(c[2] for c in cases) else 0


def write_xml(cases):
    suite = ET.Element("testsuite", name="logtest", tests=str(len(cases)), failures=str(sum(1 for c in cases if c[2])))
    for name, secs, err, note in cases:
        tc = ET.SubElement(suite, "testcase", classname="logtest", name=name, time=f"{secs:.1f}")
        if err:
            ET.SubElement(tc, "failure", message=err[:300]).text = err
        else:
            ET.SubElement(tc, "system-out").text = note
    out = HERE.parent.parent / "results"
    out.mkdir(exist_ok=True)
    ET.ElementTree(suite).write(out / "logtest.xml", encoding="utf-8", xml_declaration=True)


if __name__ == "__main__":
    cmd = sys.argv[1] if len(sys.argv) > 1 else "run"
    if cmd == "setup":
        setup()
    elif cmd == "teardown":
        teardown()
    elif cmd == "run":
        sys.exit(run(sys.argv[2:]))
    else:
        sys.exit(__doc__)
