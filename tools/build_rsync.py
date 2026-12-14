#!/usr/bin/env python3
"""Builds the static rsync that goes into the agent image (SPEC 6.9).

It runs inside the build stage of Dockerfile.agent, on Alpine with the build tools. The
version and the checksum are here and nowhere else (the SBOM reads them from this
file). To update: read the release notes, check the signature of the new tarball
(see docs/updating-rsync.md), change the two constants, build the image, run the tests.

    python3 tools/build_rsync.py --out /out
"""
import argparse
import hashlib
import pathlib
import shutil
import subprocess
import sys
import tarfile
import urllib.request

VERSION = "3.5.2"
SHA256 = "a10d591825251e070f74c98df3daad195def4ed81b4a2de16169026aea33f6c8"
URL = f"https://download.samba.org/pub/rsync/src/rsync-{VERSION}.tar.gz"
# What is switched off: fewer libraries in the binary, so fewer things to follow for CVEs.
# What stays: ACLs, extended attributes, hard links, sparse files.
CONFIGURE = ["--disable-openssl", "--disable-xxhash", "--disable-zstd", "--disable-lz4",
             "--disable-idn", "--disable-md2man"]


def run(cmd, cwd, env=None):
    print("+", " ".join(cmd), flush=True)
    subprocess.run(cmd, cwd=cwd, check=True, env=env)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", required=True, help="directory that gets rsync and COPYING")
    ap.add_argument("--work", default="/tmp/rsync-build")
    a = ap.parse_args()
    work, out = pathlib.Path(a.work), pathlib.Path(a.out)
    shutil.rmtree(work, ignore_errors=True)
    work.mkdir(parents=True)
    out.mkdir(parents=True, exist_ok=True)

    with urllib.request.urlopen(URL, timeout=120) as r:
        data = r.read()
    got = hashlib.sha256(data).hexdigest()
    if got != SHA256:
        sys.exit(f"the tarball {URL} has sha256 {got}, expected {SHA256}")
    tgz = work / "rsync.tar.gz"
    tgz.write_bytes(data)
    with tarfile.open(tgz) as t:
        t.extractall(work, filter="data")
    src = work / f"rsync-{VERSION}"

    import os
    env = {**os.environ, "LDFLAGS": "-static"}
    run(["./configure", *CONFIGURE], src, env)
    run(["make", f"-j{os.cpu_count() or 2}"], src, env)
    run(["strip", "rsync"], src)
    shutil.copy2(src / "rsync", out / "rsync")
    shutil.copy2(src / "COPYING", out / "COPYING")
    v = subprocess.run([str(out / "rsync"), "--version"], capture_output=True, text=True, check=True).stdout.splitlines()[0]
    print(v)
    if f"version {VERSION} " not in v + " ":
        sys.exit(f"the binary says {v!r}, expected {VERSION}")


if __name__ == "__main__":
    main()
