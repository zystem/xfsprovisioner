#!/usr/bin/env python3
"""Replaces the SBOM of a release with the one of tools/sbom.py (the shared release workflow runs it as `python3 -I tools/sbom_post.py SBOM`).

zystem/ci release-program.yml makes an SPDX SBOM of the source with syft, then runs this script on the file; the script
writes the SBOM of tools/sbom.py over it (the packages the program is built from, the rsync of the agent image) and the
workflow checks that the file is still a valid SPDX document. The version is the `version` of charts/xfsprovisioner/Chart.yaml,
which tools/release.py has already checked against the tag. Nothing is read from the old file.
"""
import pathlib
import re
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "tools"))  # python -I does not put the script's folder on the path
import sbom  # noqa: E402


def chart_version():
    m = re.search(r'^version:\s*"?([^"\s#]+)"?', (ROOT / "charts" / "xfsprovisioner" / "Chart.yaml").read_text(), re.M)
    if not m:
        sys.exit("Chart.yaml has no version")
    return m.group(1)


def main():
    if len(sys.argv) != 2:
        sys.exit("usage: sbom_post.py SBOM")
    sbom.main_for(chart_version(), pathlib.Path(sys.argv[1]))


if __name__ == "__main__":
    main()
