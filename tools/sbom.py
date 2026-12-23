#!/usr/bin/env python3
"""Writes the software bill of materials (SPDX 2.3, JSON) of a release.

The packages are the Go modules that the two programs are built from (what
`go list -deps` says, not everything in go.mod) and the Go toolchain.

    python3 -I tools/sbom.py --version 0.1.0 --out build/dist/xfsprovisioner.spdx.json
"""
import argparse
import datetime
import json
import os
import pathlib
import re
import subprocess
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent


def modules():
    """(path, version) of every module that holds a package of the two programs, sorted."""
    r = subprocess.run(["go", "list", "-deps", "-f", "{{with .Module}}{{.Path}} {{.Version}}{{end}}",
                        "./cmd/agent", "./cmd/provisioner"],
                       cwd=ROOT, capture_output=True, text=True, env={**os.environ, "GOFLAGS": "-mod=mod"})
    if r.returncode:
        sys.exit(f"go list failed:\n{r.stderr}")
    out = set()
    for line in r.stdout.splitlines():
        parts = line.split()
        if len(parts) == 2:
            out.add((parts[0], parts[1]))
    return sorted(out)


def go_version():
    r = subprocess.run(["go", "env", "GOVERSION"], cwd=ROOT, capture_output=True, text=True)
    if r.returncode:
        sys.exit(f"go env failed:\n{r.stderr}")
    return r.stdout.strip().removeprefix("go")


def spdx_id(name):
    return "SPDXRef-" + re.sub(r"[^A-Za-z0-9.-]", "-", name)


def pkg(name, version, download, comment=None):
    p = {"SPDXID": spdx_id(name), "name": name, "versionInfo": version, "downloadLocation": download,
         "filesAnalyzed": False, "licenseConcluded": "NOASSERTION", "licenseDeclared": "NOASSERTION",
         "copyrightText": "NOASSERTION"}
    if comment:
        p["comment"] = comment
    return p


def build(version, created):
    own = pkg("xfsprovisioner", version, f"git+https://github.com/zystem/xfsprovisioner@v{version}")
    own["licenseDeclared"] = "MIT"
    pkgs = [own]
    rels = [{"spdxElementId": "SPDXRef-DOCUMENT", "relationshipType": "DESCRIBES", "relatedSpdxElement": own["SPDXID"]}]
    for path, ver in modules():
        if path == "github.com/zystem/xfsprovisioner":
            continue
        p = pkg(path, ver, f"https://proxy.golang.org/{path}/@v/{ver}.zip")
        pkgs.append(p)
        rels.append({"spdxElementId": own["SPDXID"], "relationshipType": "STATIC_LINK", "relatedSpdxElement": p["SPDXID"]})
    gov = go_version()
    tool = pkg("go", gov, f"https://go.dev/dl/go{gov}.linux-amd64.tar.gz",
               "The toolchain and the standard library: linked into the binaries.")
    pkgs.append(tool)
    rels.append({"spdxElementId": own["SPDXID"], "relationshipType": "STATIC_LINK", "relatedSpdxElement": tool["SPDXID"]})
    # The static rsync of the agent image (SPEC 6.9): its version and checksum are in tools/build_rsync.py.
    sys.path.insert(0, str(ROOT / "tools"))
    import build_rsync
    rs = pkg("rsync", build_rsync.VERSION, build_rsync.URL,
             f"Built static into the agent image only, run as a separate process (GPL-3.0-or-later, see THIRD_PARTY.md); sha256 of the source {build_rsync.SHA256}.")
    rs["licenseDeclared"] = "GPL-3.0-or-later"
    pkgs.append(rs)
    rels.append({"spdxElementId": own["SPDXID"], "relationshipType": "CONTAINS", "relatedSpdxElement": rs["SPDXID"]})
    return {"spdxVersion": "SPDX-2.3", "dataLicense": "CC0-1.0", "SPDXID": "SPDXRef-DOCUMENT",
            "name": f"xfsprovisioner-{version}",
            "documentNamespace": f"https://github.com/zystem/xfsprovisioner/releases/tag/v{version}",
            "creationInfo": {"created": created, "creators": ["Tool: xfsprovisioner tools/sbom.py"]},
            "packages": pkgs, "relationships": rels}


def main_for(version, out):
    """Write the SBOM of `version` to the file `out` (used by tools/sbom_post.py)."""
    created = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    doc = build(version, created)
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(doc, indent=2) + "\n")
    print(f"sbom: {out} ({len(doc['packages'])} packages)")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--version", required=True)
    ap.add_argument("--out", required=True, type=pathlib.Path)
    a = ap.parse_args()
    main_for(a.version, a.out)


if __name__ == "__main__":
    main()
