#!/usr/bin/env python3
"""Builds a release and publishes it (docs/releasing.md, docs/verifying-releases.md).

    python3 -I tools/release.py --version 0.1.0 [--no-push]

The version must be the `version` and the `appVersion` of charts/xfsprovisioner/Chart.yaml, and CHANGELOG.md
must have a section `## 0.1.0` (its text is the release notes). The files of the release go to build/dist:
the two static binaries and their SHA-256, the chart (with LICENSE inside), the SBOM (tools/sbom.py) and the
VEX document (vex/). The two images are built from Dockerfile.agent and Dockerfile.provisioner.

With --no-push the images are built and the files are made, and nothing is sent anywhere. Without it: the
images and the chart are pushed to ghcr.io, the images, the chart and every file are signed with cosign
(keyless: the identity is the workflow), and a GitHub release is made with the files and their signature
bundles. The token comes from the environment variable GITHUB_TOKEN (it goes to docker and helm on their
standard input, and to gh in its environment); the owner from GITHUB_REPOSITORY_OWNER. The digests are
appended to the file named by GITHUB_OUTPUT, for the steps that make the provenance attestations.
"""
import argparse
import hashlib
import os
import re
import shutil
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
CHART = ROOT / "charts" / "xfsprovisioner"
REGISTRY = "ghcr.io"
PROGRAMS = ("agent", "provisioner")
sys.path.insert(0, str(ROOT / "tools"))
import sbom  # noqa: E402  (python -I does not put the script's folder on the path)


def run(*cmd, stdin=None, env=None):
    """A program with an argument list, never through a shell."""
    r = subprocess.run([str(c) for c in cmd], input=stdin, capture_output=True, text=True, env=env, cwd=ROOT)
    if r.returncode:
        sys.exit(f"{cmd[0]} {cmd[1] if len(cmd) > 1 else ''} failed ({r.returncode}):\n{r.stdout}{r.stderr}")
    return r.stdout + r.stderr


def chart_field(name):
    m = re.search(rf'^{name}:\s*"?([^"\s#]+)"?', (CHART / "Chart.yaml").read_text(), re.M)
    if not m:
        sys.exit(f"Chart.yaml has no {name}")
    return m.group(1)


def changelog_section(version):
    """The text under `## VERSION` up to the next `## `; the release notes."""
    text = (ROOT / "CHANGELOG.md").read_text()
    m = re.search(rf"^## {re.escape(version)}\b.*?\n(.*?)(?=^## |\Z)", text, re.M | re.S)
    if not m or not m.group(1).strip():
        sys.exit(f"CHANGELOG.md has no section '## {version}' with text: write the notes of the release first")
    return m.group(1).strip() + "\n"


def sha256_of(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--version", required=True)
    ap.add_argument("--no-push", action="store_true")
    a = ap.parse_args()
    tag = a.version if a.version.startswith("v") else "v" + a.version
    version = tag[1:]
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version):
        sys.exit(f"--version must look like 1.2.3, got {a.version!r}")
    for name in ("version", "appVersion"):
        if chart_field(name) != version:
            sys.exit(f"Chart.yaml {name} is {chart_field(name)}, not {version}: change it in the commit that is tagged")
    notes = changelog_section(version)
    owner = os.environ.get("GITHUB_REPOSITORY_OWNER", "zystem").lower()
    images = {p: f"{REGISTRY}/{owner}/xfsprovisioner-{p}" for p in PROGRAMS}
    charts = f"oci://{REGISTRY}/{owner}/charts"

    dist = ROOT / "build" / "dist"
    shutil.rmtree(dist, ignore_errors=True)
    dist.mkdir(parents=True)
    signed = []
    env = dict(os.environ, CGO_ENABLED="0", GOFLAGS="-mod=readonly", GOOS="linux", GOARCH="amd64")
    for p in PROGRAMS:
        exe = dist / f"xfsprovisioner-{p}-linux-amd64"
        run("go", "build", "-trimpath", "-buildvcs=false", "-o", exe, f"./cmd/{p}", env=env)
        (dist / f"{exe.name}.sha256").write_text(f"{sha256_of(exe)}  {exe.name}\n")
        signed.append(exe)
        run("docker", "build", "--file", f"Dockerfile.{p}", "--tag", f"{images[p]}:{version}",
            "--label", f"org.opencontainers.image.source=https://github.com/{owner}/xfsprovisioner",
            "--label", f"org.opencontainers.image.version={version}",
            "--label", "org.opencontainers.image.licenses=MIT", "--", ".")
        print(f"built {images[p]}:{version}")

    src = ROOT / "build" / "release-chart"
    shutil.rmtree(src, ignore_errors=True)
    shutil.copytree(CHART, src / "xfsprovisioner")
    shutil.copy(ROOT / "LICENSE", src / "xfsprovisioner" / "LICENSE")
    run("helm", "package", src / "xfsprovisioner", "--destination", dist)
    package = dist / f"xfsprovisioner-{version}.tgz"
    assert package.exists(), package
    print(f"packaged {package.name} ({package.stat().st_size} bytes, with LICENSE)")
    sbom.main_for(version, dist / "xfsprovisioner.spdx.json")
    shutil.copy(ROOT / "vex" / "xfsprovisioner.openvex.json", dist / "xfsprovisioner.openvex.json")
    notes_file = ROOT / "build" / "release-notes.md"
    notes_file.write_text(notes)
    signed += [package, dist / "xfsprovisioner.spdx.json", dist / "xfsprovisioner.openvex.json"]
    print("files:", ", ".join(sorted(p.name for p in dist.iterdir())))
    if a.no_push:
        print("--no-push: nothing was sent, nothing was signed")
        return

    token = os.environ.get("GITHUB_TOKEN")
    if not token:
        sys.exit("GITHUB_TOKEN is not set")
    actor = os.environ.get("GITHUB_ACTOR", owner)
    run("docker", "login", REGISTRY, "--username", actor, "--password-stdin", stdin=token)
    digests = {}
    for p in PROGRAMS:
        pushed = run("docker", "push", f"{images[p]}:{version}")
        m = re.search(r"digest: (sha256:[0-9a-f]{64})", pushed)
        if not m:
            sys.exit("docker push printed no digest:\n" + pushed)
        digests[p] = m.group(1)
        print(f"pushed {images[p]}:{version} {digests[p]}")
    run("helm", "registry", "login", REGISTRY, "--username", actor, "--password-stdin", stdin=token)
    pushed = run("helm", "push", package, charts)
    m = re.search(r"Digest: (sha256:[0-9a-f]{64})", pushed)
    if not m:
        sys.exit("helm push printed no digest:\n" + pushed)
    chart_digest = m.group(1)
    print(f"pushed {charts}/xfsprovisioner:{version} {chart_digest}")

    for p in PROGRAMS:
        run("cosign", "sign", "--yes", f"{images[p]}@{digests[p]}")
    run("cosign", "sign", "--yes", f"{charts}/xfsprovisioner@{chart_digest}".removeprefix("oci://"))
    for f in signed:
        run("cosign", "sign-blob", "--yes", "--bundle", f"{f}.sigstore.json", f)
    print("signed the images, the chart and", len(signed), "files")
    out = os.environ.get("GITHUB_OUTPUT")
    if out:
        with open(out, "a") as fh:
            fh.write(f"agent_digest={digests['agent']}\nprovisioner_digest={digests['provisioner']}\n"
                     f"chart_digest={chart_digest}\n")
    genv = dict(os.environ, GH_TOKEN=token)
    run("gh", "release", "create", tag, *sorted(dist.iterdir()), "--title", tag, "--notes-file", notes_file,
        "--verify-tag", env=genv)
    print(f"release {tag} made")


if __name__ == "__main__":
    main()
