#!/usr/bin/env python3
"""The end of the release job: check the build provenance of the files it made, and publish the bundle with them.

actions/attest-build-provenance has just signed the provenance of the binaries and of the chart archive (one bundle,
the path of which is given with --bundle) and of the two images (by digest, in the registry). This program

  1. runs `gh attestation verify` on every file and on both images: a failure fails the release;
  2. copies the bundle next to each file as `<file>.intoto.jsonl`, runs `gh attestation verify --bundle` on it (so that
     a consumer who has the file and its bundle can check it with no network access to GitHub's API), and
  3. uploads the bundles to the GitHub release.

Every program gets an argument list, never a shell. `gh` needs GH_TOKEN in the environment (the workflow gives it).

    python3 -I tools/release_provenance.py --repo OWNER/REPO --tag vX.Y.Z --bundle PATH \
        --image ghcr.io/OWNER/xfsprovisioner-agent@sha256:... --image ghcr.io/OWNER/xfsprovisioner-provisioner@sha256:...
    add --dry-run to print the commands and run none of them
"""
import argparse
import pathlib
import shutil
import subprocess
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent
DIST = ROOT / "build" / "dist"


def run(cmd, dry):
    print("$ " + " ".join(cmd), flush=True)
    if dry:
        return
    p = subprocess.run(cmd, cwd=ROOT, text=True, capture_output=True)
    print((p.stdout + p.stderr).strip(), flush=True)
    if p.returncode != 0:
        sys.exit(f"FAILED ({p.returncode}): {' '.join(cmd)}")


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--repo", required=True, help="OWNER/REPO")
    ap.add_argument("--tag", required=True)
    ap.add_argument("--bundle", required=True, help="the bundle that actions/attest-build-provenance wrote for the files")
    ap.add_argument("--image", action="append", default=[], help="an image by digest, as ghcr.io/OWNER/NAME@sha256:...; may be repeated")
    ap.add_argument("--dist", default=str(DIST))
    ap.add_argument("--dry-run", action="store_true")
    a = ap.parse_args()
    if not a.repo.count("/") == 1 or a.repo.startswith("-") or not a.tag.startswith("v"):
        sys.exit("--repo must be OWNER/REPO and --tag must be vX.Y.Z")
    dist = pathlib.Path(a.dist)
    # the files that the provenance is for: the same ones that release.yml names as `subject-path`
    files = sorted([p for p in dist.glob("xfsprovisioner-*-linux-amd64")] + list(dist.glob("xfsprovisioner-*.tgz")))
    if len(files) != 3:
        sys.exit(f"expected the two binaries and the chart archive in {dist}, found {[p.name for p in files]}")
    bundle = pathlib.Path(a.bundle)
    if not a.dry_run and not bundle.is_file():
        sys.exit(f"no bundle at {bundle}")
    for f in files:
        run(["gh", "attestation", "verify", str(f), "--repo", a.repo], a.dry_run)
    for image in a.image:
        if "@sha256:" not in image:
            sys.exit(f"{image}: an image is verified by its digest")
        run(["gh", "attestation", "verify", "oci://" + image, "--repo", a.repo], a.dry_run)
    uploads = []
    for f in files:
        copy = f.with_name(f.name + ".intoto.jsonl")
        if not a.dry_run:
            shutil.copyfile(bundle, copy)
        run(["gh", "attestation", "verify", str(f), "--repo", a.repo, "--bundle", str(copy)], a.dry_run)
        uploads.append(str(copy))
    run(["gh", "release", "upload", a.tag, *uploads, "--repo", a.repo, "--clobber"], a.dry_run)
    print(f"provenance of {len(files)} files and {len(a.image)} images verified; {len(uploads)} bundles uploaded")


if __name__ == "__main__":
    main()
