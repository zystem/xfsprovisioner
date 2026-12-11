#!/usr/bin/env python3
"""Run the unit tests and write JUnit XML to results/unit.xml.

The file system tests need XFS with project quota and are not run here: the run
says so (XFSP_FS_TESTS=off) and names where they run (tools/cluster_fs_test.py
and tools/loop_xfs_test.py). Set XFSP_TEST_BASE to run them here instead.
"""
import os
import pathlib
import subprocess
import sys

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import junit  # noqa: E402

ROOT = pathlib.Path(__file__).resolve().parent.parent


def main():
    env = dict(os.environ, GOFLAGS="-mod=mod")
    if not env.get("XFSP_TEST_BASE"):
        env["XFSP_FS_TESTS"] = "off"
        print("NOT RUN here: the file system tests (need XFS with prjquota). "
              "They run with tools/cluster_fs_test.py and tools/loop_xfs_test.py.")
    p = subprocess.run(["go", "test", "-race", "-json", "-buildvcs=false", "./..."], cwd=ROOT, env=env,
                       capture_output=True, text=True)
    suite = junit.go_test_to_junit(p.stdout.splitlines(), "unit")
    out = ROOT / "results" / "unit.xml"
    junit.write_junit(out, [suite])
    tests, fails = junit.check_junit(out, expect_min_tests=50)
    skipped = suite.get("skipped")
    print(f"{tests} tests, {fails} failed, {skipped} skipped; exit code of go test {p.returncode}")
    if p.returncode != 0 or fails:
        sys.stderr.write(p.stderr[-2000:])
        sys.exit(1)


if __name__ == "__main__":
    main()
