#!/usr/bin/env python3
"""Runs every native Go fuzz target for a time each; writes results/fuzz.xml (JUnit).

The targets are the `FuzzXxx` functions of the `_test.go` files (a parser of input that the program does not control:
SPEC.md, docs/testing.md). Each one runs as `go test <package> -run '^$' -fuzz '^FuzzXxx$' -fuzztime <seconds>s`, one at a time (the tool allows one
target for each run). A target that finds an input fails; Go has then written the input to `testdata/fuzz/FuzzXxx/` of its package, which is the regression
test: it is replayed by every `go test`, so it is committed together with the fix. The seed inputs are in the code (`f.Add`).

    python3 tools/fuzz.py --seconds 30        a short run, every pull request
    python3 tools/fuzz.py --seconds 1800      the long run, every week

The time that really ran is printed (the sum of the targets' `-fuzztime`). The exit code is 1 when a target failed or no target ran.
"""
import argparse
import os
import pathlib
import re
import subprocess
import sys
import time
import xml.etree.ElementTree as ET

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import junit  # noqa: E402

ROOT = pathlib.Path(__file__).resolve().parent.parent


def go(*args, env=None):
    return subprocess.run(["go", *args], cwd=ROOT, env=env, capture_output=True, text=True)


def toolchain():
    for line in (ROOT / "go.mod").read_text().splitlines():
        if line.startswith("go "):
            return "go" + line.split()[1]
    sys.exit("no go line in go.mod")


def targets(env):
    """(package, name) of every fuzz target."""
    out = []
    listing = go("list", "-f", "{{.ImportPath}}", "./...", env=env)
    if listing.returncode != 0:
        sys.exit(listing.stderr)
    for pkg in listing.stdout.split():
        names = go("test", pkg, "-list", "^Fuzz", env=env).stdout.split()
        out += [(pkg, n) for n in names if re.fullmatch(r"Fuzz\w+", n)]
    return out


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--seconds", type=int, default=30, help="time for each target")
    ap.add_argument("--only", help="run only the targets whose name contains this")
    a = ap.parse_args()
    env = dict(os.environ, GOFLAGS="-mod=mod", GOTOOLCHAIN=toolchain())
    found = [t for t in targets(env) if not a.only or a.only in t[1]]
    if not found:
        sys.exit("no fuzz target found")
    suite = ET.Element("testsuite", name="fuzz")
    failed, ran = 0, 0.0
    for pkg, name in found:
        t0 = time.time()
        p = go("test", pkg, "-run", "^$", "-fuzz", f"^{name}$", f"-fuzztime={a.seconds}s", env=env)
        took = time.time() - t0
        ran += took
        text = (p.stdout + p.stderr).strip()
        tc = ET.SubElement(suite, "testcase", classname=pkg, name=name, time=f"{took:.1f}")
        if p.returncode != 0:
            failed += 1
            ET.SubElement(tc, "failure", message=f"{name} found a failing input or did not run").text = text[-4000:]
            print(f"FAIL {pkg} {name} ({took:.0f} s)\n{text[-2500:]}", flush=True)
        else:
            execs = re.findall(r"execs: (\d+)", text)
            print(f"PASS {pkg} {name} ({took:.0f} s, {execs[-1] if execs else '?'} execs)", flush=True)
    suite.set("tests", str(len(found)))
    suite.set("failures", str(failed))
    props = ET.SubElement(suite, "properties")
    ET.SubElement(props, "property", name="seconds_run", value=f"{ran:.0f}")
    out = ROOT / "results" / "fuzz.xml"
    junit.write_junit(out, [suite])
    tests, fails = junit.check_junit(out, expect_min_tests=len(found))
    print(f"{tests} targets, {fails} failed, {ran:.0f} s run")
    sys.exit(1 if fails else 0)


if __name__ == "__main__":
    main()
