#!/usr/bin/env python3
"""Build the two images with docker.

    tools/build_images.py [--registry ghcr.io/zystem] [--tag 0.1.0]

Prints the image names and sizes. Nothing is pushed.
"""
import argparse
import pathlib
import subprocess
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent
PROGRAMS = ("agent", "provisioner")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--registry", default="ghcr.io/zystem")
    ap.add_argument("--tag", default="dev")
    a = ap.parse_args()
    for p in PROGRAMS:
        name = f"{a.registry}/xfsprovisioner-{p}:{a.tag}"
        r = subprocess.run(["docker", "build", "-f", f"Dockerfile.{p}", "-t", name, "."], cwd=ROOT)
        if r.returncode != 0:
            sys.exit(f"build of {name} failed")
        size = subprocess.run(["docker", "image", "inspect", "--format", "{{.Size}}", name],
                              capture_output=True, text=True, check=True).stdout.strip()
        print(f"{name} {int(size) / 1e6:.1f} MB")


if __name__ == "__main__":
    main()
