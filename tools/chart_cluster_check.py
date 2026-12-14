#!/usr/bin/env python3
"""Checks the chart against a real API server, with the door of the agent on (SPEC 6.9).

It needs no image: it renders the chart with helm, lets the API server validate every
object (a server-side dry run: the host port, the volumes, the RBAC), really applies only the RBAC
objects under a name of its own, asks the API server what the ServiceAccount of the agents may do
(`tokenreviews`: yes with the door on, no with it off), and compares the arguments of the agent with
the names in the chart. It removes what it made, also after a failure. Results: JUnit XML.

    tools/chart_cluster_check.py --context admin@home
"""
import argparse
import json
import pathlib
import subprocess
import sys

import yaml

from cluster_e2e import Report, run

ROOT = pathlib.Path(__file__).resolve().parent.parent
NS = "xfsp-chartcheck"
NAME = "xfsp-chartcheck"
RBAC_KINDS = ("ServiceAccount", "ClusterRole", "ClusterRoleBinding", "Role", "RoleBinding")


def render(door, port=8443):
    args = ["helm", "template", "chartcheck", "charts/xfsprovisioner", "--namespace", NS, "--set", f"nameOverride={NAME}",
            "--set", "agent.hostPath=/var/mnt/logs", "--set", "storageClass.parameters.basePath=/var/mnt/logs/scratch",
            "--set", f"agent.door.enabled={str(door).lower()}", "--set", f"agent.door.port={port}",
            "--set", "provisioner.enableMove=true"]
    r = run(args, cwd=ROOT, capture_output=True)
    if r.returncode:
        sys.exit(f"helm template failed:\n{r.stderr}")
    return [d for d in yaml.safe_load_all(r.stdout) if d]


def kubectl(ctx, *args, input=None):
    return run(["kubectl", "--context", ctx, *args], input=input, capture_output=True)


def apply(ctx, docs, *flags):
    return kubectl(ctx, "apply", *flags, "-f", "-", input=json.dumps({"apiVersion": "v1", "kind": "List", "items": docs}))


def can_i(ctx, verb, resource):
    r = kubectl(ctx, "auth", "can-i", verb, resource, "--as", f"system:serviceaccount:{NS}:{NAME}-agent")
    return r.stdout.strip()


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--context", required=True)
    ap.add_argument("--results", default=str(ROOT / "results"))
    a = ap.parse_args()
    ctx, rep = a.context, Report()
    on, off = render(True), render(False)

    def ds(docs):
        return [d for d in docs if d["kind"] == "DaemonSet"][0]

    def args_and_ports():
        c = ds(on)["spec"]["template"]["spec"]["containers"][0]
        sa = [d["metadata"]["name"] for d in on if d["kind"] == "ServiceAccount" and d["metadata"]["name"].endswith("-agent")][0]
        assert f"--door-service-account={NS}/{sa}" in c["args"], c["args"]
        assert "--door-addr=:8443" in c["args"], c["args"]
        door = [p for p in c["ports"] if p["name"] == "door"]
        assert door and door[0]["hostPort"] == 8443 and door[0]["containerPort"] == 8443, c["ports"]
        c0 = ds(off)["spec"]["template"]["spec"]["containers"][0]
        assert not [x for x in c0["args"] if x.startswith("--door")] and not [p for p in c0["ports"] if p["name"] == "door"], c0
        pv = [d for d in on if d["kind"] == "Deployment"][0]["spec"]["template"]["spec"]["containers"][0]["args"]
        assert "--enable-move" in pv, pv
    rep.case("chart: the agent's door arguments name the ServiceAccount of the chart and the port, and are absent with the door off", args_and_ports)

    created = False
    try:
        r = kubectl(ctx, "create", "namespace", NS)
        created = r.returncode == 0
        kubectl(ctx, "label", "namespace", NS, "pod-security.kubernetes.io/enforce=privileged", "--overwrite")

        def server_dry_run():
            r = apply(ctx, on, "--dry-run=server")
            assert r.returncode == 0, r.stderr
        rep.case("chart: the API server accepts every object with the door on (server-side dry run)", server_dry_run)

        def rbac_follows_the_door():
            rbac = lambda docs: [d for d in docs if d["kind"] in RBAC_KINDS]
            r = apply(ctx, rbac(on))
            assert r.returncode == 0, r.stderr
            assert can_i(ctx, "create", "tokenreviews.authentication.k8s.io") == "yes", "the agent cannot create tokenreviews with the door on"
            assert can_i(ctx, "patch", "nodes") == "yes", "the agent cannot patch nodes (it publishes the fingerprint there)"
            r = apply(ctx, rbac(off))
            assert r.returncode == 0, r.stderr
            assert can_i(ctx, "create", "tokenreviews.authentication.k8s.io") == "no", "the agent can create tokenreviews with the door off"
        rep.case("chart: the agent may create tokenreviews only with the door on", rbac_follows_the_door)
    finally:
        kubectl(ctx, "delete", "clusterrole,clusterrolebinding", "-l", "app.kubernetes.io/instance=chartcheck")
        for kind in ("clusterrole", "clusterrolebinding"):
            kubectl(ctx, "delete", kind, f"{NAME}-agent", f"{NAME}-provisioner")
        if created:
            kubectl(ctx, "delete", "namespace", NS, "--wait=true", "--timeout=120s")
    out = pathlib.Path(a.results)
    out.mkdir(parents=True, exist_ok=True)
    rep.write(out / "chart_cluster_check.xml")
    print(f"{len(rep.cases)} cases, {sum(1 for c in rep.cases if c[2])} failed")
    sys.exit(1 if rep.failed else 0)


if __name__ == "__main__":
    main()
