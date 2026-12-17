#!/usr/bin/env python3
"""Static checks of the Go code; writes results/code_checks.xml (JUnit).

Each check is one test case: gofmt, go vet, staticcheck, govulncheck, golangci-lint. A check
that finds something fails; the exit code is 1 when any fails. The tool
versions are pinned here, so a change of a tool is a change of this file.

    python3 tools/code_checks.py                       all of them -> results/code_checks.xml
    python3 tools/code_checks.py --only govulncheck    one of them -> results/code_checks-govulncheck.xml
"""
import argparse
import os
import pathlib
import subprocess
import sys
import time
import xml.etree.ElementTree as ET

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import junit  # noqa: E402

ROOT = pathlib.Path(__file__).resolve().parent.parent
STATICCHECK = "honnef.co/go/tools/cmd/staticcheck@v0.8.2"  # 2026.2.2; 2026.1 cannot read Go 1.27
GOVULNCHECK = "golang.org/x/vuln/cmd/govulncheck@v1.11.0"
GOLANGCI = "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0"  # .golangci.yml; it reads the history (new-from-rev): checkout with fetch-depth 0

# name, argument list, whether any output at all is a failure
CHECKS = [
    ("gofmt", ["gofmt", "-l", "cmd", "internal"], True),
    ("go vet", ["go", "vet", "-buildvcs=false", "./..."], False),
    ("staticcheck", ["go", "run", STATICCHECK, "./..."], False),
    ("govulncheck", ["go", "run", GOVULNCHECK, "./..."], False),
    ("golangci-lint", ["go", "run", GOLANGCI, "run", "./..."], False),
]


def toolchain():
    """The Go of go.mod. `go run tool@version` runs outside the module, so it would build the tools with
    whatever `go` is first in PATH; a tool built with an older Go cannot read newer code."""
    for line in (ROOT / "go.mod").read_text().splitlines():
        if line.startswith("go "):
            return "go" + line.split()[1]
    sys.exit("no go line in go.mod")


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--only", choices=[c[0] for c in CHECKS], help="run one check (the workflow govulncheck runs only that one)")
    args = ap.parse_args()
    checks = [c for c in CHECKS if args.only in (None, c[0])]
    env = dict(os.environ, GOFLAGS="-mod=mod", GOTOOLCHAIN=toolchain())
    suite = ET.Element("testsuite", name="code_checks")
    failed = 0
    for name, cmd, output_fails in checks:
        t0 = time.time()
        p = subprocess.run(cmd, cwd=ROOT, env=env, capture_output=True, text=True)
        text = (p.stdout + p.stderr).strip()
        tc = ET.SubElement(suite, "testcase", classname="code_checks", name=name,
                           time=f"{time.time() - t0:.1f}")
        bad = p.returncode != 0 or (output_fails and p.stdout.strip() != "")
        if bad:
            failed += 1
            ET.SubElement(tc, "failure", message=f"{name} found problems").text = text
            print(f"FAIL {name}\n{text[-3000:]}")
        else:
            print(f"PASS {name}")
    suite.set("tests", str(len(checks)))
    suite.set("failures", str(failed))
    out = ROOT / "results" / (f"code_checks-{args.only.replace(' ', '-')}.xml" if args.only else "code_checks.xml")
    junit.write_junit(out, [suite])
    tests, fails = junit.check_junit(out, expect_min_tests=len(checks))
    print(f"{tests} checks, {fails} failed")
    sys.exit(1 if fails else 0)


if __name__ == "__main__":
    main()
