#!/usr/bin/env python3
"""Builds the files and the images of a release and pushes them (docs/releasing.md, docs/verifying-releases.md).

    python3 -I tools/release.py --version 0.1.0 [--no-push] [--stage all|build|chart]

The version must be the `version` and the `appVersion` of charts/xfsprovisioner/Chart.yaml, and CHANGELOG.md
must have a section `## 0.1.0` (the shared release workflow takes its text as the release notes). The files go to
build/dist: the two static binaries, the chart archive (with LICENSE inside) and the VEX document (vex/). The two
images are built from Dockerfile.agent and Dockerfile.provisioner. The SBOM is written later, by
tools/sbom_post.py, which the shared workflow runs on its own SBOM.

This program does not sign anything and does not make the GitHub release: the job `release` of
.github/workflows/release.yml calls release-program.yml of zystem/ci for that (signatures, attestations,
SHA256SUMS, `gh attestation verify`, the release). What is left here is what only this project knows how to do.

--no-push: the images are built and the files are made, nothing is sent anywhere. The workflow runs the stages one
by one, so that its own steps push the images with `docker push` (a publishing step that the OpenSSF Scorecard check
Packaging can see): `--stage build` makes the files and the images and writes the image names to GITHUB_OUTPUT; the
workflow logs in and pushes the images; `--stage chart` reads the digests of the pushed images, pushes the chart and
writes the three digests to GITHUB_OUTPUT. `--stage all` (the default) does the three by itself, for a person. The
token comes from GITHUB_TOKEN (it goes to docker and helm on their standard input), the owner from
GITHUB_REPOSITORY_OWNER.
"""
import argparse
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


def run(*cmd, stdin=None, env=None):
    """A program with an argument list, never through a shell."""
    r = subprocess.run([str(c) for c in cmd], input=stdin, capture_output=True, text=True, env=env, cwd=ROOT)
    if r.returncode:
        sys.exit(f"{cmd[0]} {cmd[1] if len(cmd) > 1 else ''} failed ({r.returncode}):\n{r.stdout}{r.stderr}")
    return r.stdout + r.stderr


def pushed_digest(repo, image):
    """The digest the registry gave the image `image` when it was pushed, from the local image's RepoDigests."""
    shown = run("docker", "image", "inspect", "--format", "{{range .RepoDigests}}{{println .}}{{end}}", "--", image)
    m = re.search(rf"^{re.escape(repo)}@(sha256:[0-9a-f]{{64}})$", shown, re.M)
    if not m:
        sys.exit(f"{image} has no digest from {repo}: it was not pushed\n{shown}")
    return m.group(1)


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


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--version", required=True)
    ap.add_argument("--no-push", action="store_true")
    ap.add_argument("--stage", choices=("all", "build", "chart"), default="all")
    a = ap.parse_args()
    tag = a.version if a.version.startswith("v") else "v" + a.version
    version = tag[1:]
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version):
        sys.exit(f"--version must look like 1.2.3, got {a.version!r}")
    for name in ("version", "appVersion"):
        if chart_field(name) != version:
            sys.exit(f"Chart.yaml {name} is {chart_field(name)}, not {version}: change it in the commit that is tagged")
    changelog_section(version)  # stops here when the notes are not written
    owner = os.environ.get("GITHUB_REPOSITORY_OWNER", "zystem").lower()
    images = {p: f"{REGISTRY}/{owner}/xfsprovisioner-{p}" for p in PROGRAMS}
    charts = f"oci://{REGISTRY}/{owner}/charts"

    dist = ROOT / "build" / "dist"
    package = dist / f"xfsprovisioner-{version}.tgz"
    made = [dist / f"xfsprovisioner-{p}-linux-amd64" for p in PROGRAMS] + [package, dist / "xfsprovisioner.openvex.json"]
    if a.stage != "chart":
        build(version, owner, images, dist, package)
        if a.no_push or a.stage == "build":
            if a.no_push:
                print("--no-push: nothing was sent")
            return
    else:
        for f in made:
            if not f.exists():
                sys.exit(f"{f} is missing: run --stage build first")
    publish(a, tag, owner, images, charts, package)


def build(version, owner, images, dist, package):
    shutil.rmtree(dist, ignore_errors=True)
    dist.mkdir(parents=True)
    env = dict(os.environ, CGO_ENABLED="0", GOFLAGS="-mod=readonly", GOOS="linux", GOARCH="amd64")
    for p in PROGRAMS:
        exe = dist / f"xfsprovisioner-{p}-linux-amd64"
        run("go", "build", "-trimpath", "-buildvcs=false", "-o", exe, f"./cmd/{p}", env=env)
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
    assert package.exists(), package
    print(f"packaged {package.name} ({package.stat().st_size} bytes, with LICENSE)")
    shutil.copy(ROOT / "vex" / "xfsprovisioner.openvex.json", dist / "xfsprovisioner.openvex.json")
    print("files:", ", ".join(sorted(p.name for p in dist.iterdir())))
    out = os.environ.get("GITHUB_OUTPUT")
    if out:
        with open(out, "a") as fh:
            fh.write(f"agent_image={images['agent']}:{version}\nprovisioner_image={images['provisioner']}:{version}\n")


def publish(a, tag, owner, images, charts, package):
    version = tag[1:]
    token = os.environ.get("GITHUB_TOKEN")
    if not token:
        sys.exit("GITHUB_TOKEN is not set")
    actor = os.environ.get("GITHUB_ACTOR", owner)
    digests = {}
    if a.stage == "all":
        run("docker", "login", REGISTRY, "--username", actor, "--password-stdin", stdin=token)
        for p in PROGRAMS:
            run("docker", "push", f"{images[p]}:{version}")
    for p in PROGRAMS:
        digests[p] = pushed_digest(images[p], f"{images[p]}:{version}")
        print(f"pushed {images[p]}:{version} {digests[p]}")
    run("helm", "registry", "login", REGISTRY, "--username", actor, "--password-stdin", stdin=token)
    pushed = run("helm", "push", package, charts)
    m = re.search(r"Digest: (sha256:[0-9a-f]{64})", pushed)
    if not m:
        sys.exit("helm push printed no digest:\n" + pushed)
    chart_digest = m.group(1)
    print(f"pushed {charts}/xfsprovisioner:{version} {chart_digest}")

    out = os.environ.get("GITHUB_OUTPUT")
    if out:
        with open(out, "a") as fh:
            fh.write(f"agent_digest={digests['agent']}\nprovisioner_digest={digests['provisioner']}\n"
                     f"chart_digest={chart_digest}\n")


if __name__ == "__main__":
    main()
