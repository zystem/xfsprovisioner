#!/usr/bin/env python3
"""Run the file system tests on a loop-device XFS with project quota.

Needs root (mount, mknod), mkfs.xfs and a kernel with XFS quota. Makes a 512 MiB
sparse file, formats and mounts it with prjquota, runs the tests of
./internal/volume and ./internal/preflight with XFSP_TEST_BASE set, unmounts and
removes everything, also after a failure. Writes results/loop_volume.xml.

    sudo tools/loop_xfs_test.py
"""
import os
import pathlib
import subprocess
import sys
import tempfile

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import junit  # noqa: E402

ROOT = pathlib.Path(__file__).resolve().parent.parent
PACKAGES = ["./internal/volume", "./internal/preflight"]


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
            p = run(["go", "test", "-json", "-buildvcs=false", *PACKAGES], cwd=ROOT, env=env, capture_output=True)
            suite = junit.go_test_to_junit(p.stdout.splitlines(), "loop_volume")
            out = ROOT / "results" / "loop_volume.xml"
            junit.write_junit(out, [suite])
            tests, fails = junit.check_junit(out, expect_min_tests=20)
            print(f"{tests} tests, {fails} failed, {suite.get('skipped')} skipped; go test exit code {p.returncode}")
            if p.returncode != 0 or fails or suite.get("skipped") != "0":
                sys.stderr.write(p.stderr[-2000:])
                sys.exit(1)
        finally:
            run(["umount", "--", str(mnt)])


if __name__ == "__main__":
    main()
