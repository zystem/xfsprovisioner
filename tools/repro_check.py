#!/usr/bin/env python3
"""Builds both programs twice, in two different directories, and compares the SHA-256 of the files.

A release binary is made with `go build -trimpath` (tools/release.py); this proves that a repeat build gives
the same bytes. Writes results/repro.xml (JUnit); exit 1 when any program differs.

    python3 tools/repro_check.py
"""
import hashlib
import os
import pathlib
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import junit  # noqa: E402

ROOT = pathlib.Path(__file__).resolve().parent.parent
PROGRAMS = ("agent", "provisioner")


def build(program, out):
    env = dict(os.environ, CGO_ENABLED="0", GOFLAGS="-mod=readonly", GOOS="linux", GOARCH="amd64")
    r = subprocess.run(["go", "build", "-trimpath", "-buildvcs=false", "-o", str(out), f"./cmd/{program}"],
                       cwd=ROOT, env=env, capture_output=True, text=True)
    if r.returncode:
        sys.exit(f"go build {program} failed:\n{r.stderr}")
    return hashlib.sha256(out.read_bytes()).hexdigest()


def main():
    suite = ET.Element("testsuite", name="repro")
    failed = 0
    with tempfile.TemporaryDirectory(prefix="xfsp-repro-") as tmp:
        for p in PROGRAMS:
            a = build(p, pathlib.Path(tmp, "one", p))
            b = build(p, pathlib.Path(tmp, "two", p))
            tc = ET.SubElement(suite, "testcase", classname="repro", name=f"{p} builds to the same bytes")
            if a != b:
                failed += 1
                ET.SubElement(tc, "failure", message=f"{p}: {a} != {b}")
            print(f"{'PASS' if a == b else 'FAIL'} {p} {a[:16]}")
    suite.set("tests", str(len(PROGRAMS)))
    suite.set("failures", str(failed))
    out = ROOT / "results" / "repro.xml"
    junit.write_junit(out, [suite])
    tests, fails = junit.check_junit(out, expect_min_tests=len(PROGRAMS))
    print(f"{tests} builds compared, {fails} differ")
    sys.exit(1 if fails else 0)


if __name__ == "__main__":
    main()
