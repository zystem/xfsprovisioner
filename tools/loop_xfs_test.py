#!/usr/bin/env python3
"""Run the file system tests on a loop-device XFS with project quota.

Needs root (mount, mknod), mkfs.xfs and a kernel with XFS quota. Makes a 512 MiB
sparse file, formats and mounts it with prjquota, runs the tests of
./internal/volume and ./internal/preflight with XFSP_TEST_BASE set, unmounts and
removes everything, also after a failure. Writes results/loop_volume.xml.

With --full it runs every package of ./internal with the file system tests ON,
under the race detector, and measures statement coverage over ./internal/...
(a profile in results/cover.out). It fails when the coverage is below
MIN_COVERAGE percent and writes results/loop_full.xml.

    sudo tools/loop_xfs_test.py [--full]
"""
import os
import pathlib
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import junit  # noqa: E402

ROOT = pathlib.Path(__file__).resolve().parent.parent
PACKAGES = ["./internal/volume", "./internal/preflight"]
MIN_COVERAGE = 80.0  # percent of statements; never lowered to make a run pass


def run(cmd, **kw):
    """A program with an argument list, never through a shell."""
    return subprocess.run(cmd, check=False, text=True, **kw)


def main():
    if os.geteuid() != 0:
        sys.exit("NOT RUN: needs root (mount, mknod). Run it with sudo, or use tools/cluster_fs_test.py")
    with tempfile.TemporaryDirectory(prefix="xfsp-loop-") as tmp:
        tmp = pathlib.Path(tmp)
        img, mnt = tmp / "xfs.img", tmp / "mnt"
        mnt.mkdir()
        with open(img, "wb") as f:
            f.truncate(512 << 20)
        r = run(["mkfs.xfs", "-q", "--", str(img)], capture_output=True)
        if r.returncode != 0:
            sys.exit(f"mkfs.xfs failed: {r.stderr}")
        r = run(["mount", "-o", "loop,prjquota", "--", str(img), str(mnt)], capture_output=True)
        if r.returncode != 0:
            sys.exit(f"NOT RUN: mount failed (no loop device or no XFS quota in this kernel): {r.stderr}")
        try:
            env = dict(os.environ, GOFLAGS="-mod=mod", XFSP_TEST_BASE=str(mnt))
            env.pop("XFSP_FS_TESTS", None)
            full = "--full" in sys.argv[1:]
            if full:
                profile = ROOT / "results" / "cover.out"
                profile.parent.mkdir(exist_ok=True)
                cmd = ["go", "test", "-race", "-json", "-buildvcs=false", f"-coverprofile={profile}",
                       "-coverpkg=./internal/...", "./internal/..."]
                name, min_tests = "loop_full", 50
            else:
                cmd = ["go", "test", "-json", "-buildvcs=false", *PACKAGES]
                name, min_tests = "loop_volume", 20
            p = run(cmd, cwd=ROOT, env=env, capture_output=True)
            suite = junit.go_test_to_junit(p.stdout.splitlines(), name)
            if full and p.returncode == 0:
                pct = junit.coverage_percent(profile)
                tc = ET.SubElement(suite, "testcase", classname="coverage", name=f"statements >= {MIN_COVERAGE}%")
                if pct < MIN_COVERAGE:
                    ET.SubElement(tc, "failure", message=f"coverage {pct:.1f}% is below {MIN_COVERAGE}%")
                    suite.set("failures", str(int(suite.get("failures")) + 1))
                suite.set("tests", str(int(suite.get("tests")) + 1))
                print(f"statement coverage of ./internal/...: {pct:.1f}% (minimum {MIN_COVERAGE}%)")
            out = ROOT / "results" / (name + ".xml")
            junit.write_junit(out, [suite])
            tests, fails = junit.check_junit(out, expect_min_tests=min_tests)
            print(f"{tests} tests, {fails} failed, {suite.get('skipped')} skipped; go test exit code {p.returncode}")
            if p.returncode != 0 or fails or suite.get("skipped") != "0":
                sys.stderr.write(p.stderr[-2000:])
                sys.exit(1)
        finally:
            run(["umount", "--", str(mnt)])


if __name__ == "__main__":
    main()
