#!/usr/bin/env python3
"""Check that the documents say what the code does. Writes results/doc_tests.xml.

- every flag of both programs (from `-h`) has a line in docs/reference/flags.md, and the
  page names no flag that does not exist;
- every StorageClass parameter of internal/class/class.go has a line in
  docs/reference/storageclass.md, and the reverse;
- every metric name in internal/observe has a line in docs/reference/metrics.md, and the reverse;
- every Event reason in the code has a line in docs/reference/events.md, and the reverse;
- every preflight reason is in docs/troubleshooting.md;
- every value of charts/xfsprovisioner/values.yaml is in docs/reference/chart-values.md;
- the try-it of the README is run and its output compared;
- every relative link of the Markdown files points to a file that exists;
- the chart renders with helm (lint and template), and without the required values it refuses.
"""
import os
import pathlib
import re
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET

ROOT = pathlib.Path(__file__).resolve().parent.parent
DOCS = ROOT / "docs"
sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import junit  # noqa: E402


def run(cmd, **kw):
    return subprocess.run(cmd, check=False, text=True, capture_output=True, cwd=ROOT, **kw)


def read(p):
    return pathlib.Path(p).read_text(encoding="utf-8")


def build(tmp):
    env = dict(os.environ, GOFLAGS="-mod=mod", CGO_ENABLED="0")
    for n in ("agent", "provisioner"):
        r = run(["go", "build", "-buildvcs=false", "-o", str(tmp / n), f"./cmd/{n}"], env=env)
        if r.returncode:
            raise RuntimeError(r.stderr)


def flags_of(binary):
    r = run([str(binary), "-h"])
    return set(re.findall(r"^\s+-([a-z][a-z-]*)", r.stderr, re.M))


def backticked(text, pattern):
    return set(re.findall(r"`(" + pattern + r")`", text))


def diff(name, code, doc):
    miss = sorted(code - doc)
    extra = sorted(doc - code)
    msg = []
    if miss:
        msg.append(f"in the code but not in the page: {miss}")
    if extra:
        msg.append(f"in the page but not in the code: {extra}")
    if msg:
        raise AssertionError(f"{name}: " + "; ".join(msg))


def values_paths(text):
    """Dotted paths of the mappings and scalars in values.yaml (comments and lists skipped)."""
    paths, stack = [], []
    for line in text.splitlines():
        m = re.match(r"^(\s*)([A-Za-z][A-Za-z0-9]*):(.*)$", line)
        if not m or line.lstrip().startswith("#"):
            continue
        indent = len(m.group(1)) // 2
        stack = stack[:indent] + [m.group(2)]
        if len(stack) == indent + 1:
            paths.append(".".join(stack))
    return paths


def main():
    cases = []

    def case(name, fn):
        try:
            fn()
            cases.append((name, None))
            print("PASS", name)
        except Exception as e:  # a failed check is a failed case
            cases.append((name, f"{type(e).__name__}: {e}"))
            print("FAIL", name, "-", e)

    with tempfile.TemporaryDirectory() as t:
        tmp = pathlib.Path(t)
        build(tmp)

        def flags():
            text = read(DOCS / "reference/flags.md")
            agent_part, prov_part = text.split("## provisioner")
            diff("agent flags", flags_of(tmp / "agent"), {x.lstrip("-") for x in backticked(agent_part, r"--[a-z-]+")})
            diff("provisioner flags", flags_of(tmp / "provisioner"), {x.lstrip("-") for x in backticked(prov_part, r"--[a-z-]+")})
        case("every flag is in flags.md and the reverse", flags)

        def params():
            code = {m.lower() for m in re.findall(r'case "([a-z]+)"', read(ROOT / "internal/class/class.go"))}
            page = read(DOCS / "reference/storageclass.md").split("## Annotations")[0]
            rows = {m.lower() for m in re.findall(r"^\| `([A-Za-z]+)` \|", page, re.M)}
            diff("StorageClass parameters", code, rows)
        case("every StorageClass parameter is in storageclass.md and the reverse", params)

        def metrics():
            code = set(re.findall(r'"(xfsprovisioner_[a-z_]+)"', read(ROOT / "internal/observe/observe.go")))
            page = read(DOCS / "reference/metrics.md").split("## Alerts")[0]
            diff("metrics", code, backticked(page, r"xfsprovisioner_[a-z_]+"))
        case("every metric is in metrics.md and the reverse", metrics)

        def alerts():
            code = set(re.findall(r'"(xfsprovisioner_[a-z_]+)"', read(ROOT / "internal/observe/observe.go")))
            used = set(re.findall(r"xfsprovisioner_[a-z_]+", read(DOCS / "reference/metrics.md").split("## Alerts")[1]))
            unknown = sorted(used - code)
            assert not unknown, f"alert expressions use unknown metrics: {unknown}"
        case("alert examples use metrics that exist", alerts)

        def events():
            src = ""
            for p in (ROOT / "internal").rglob("*.go"):
                if not p.name.endswith("_test.go"):
                    src += read(p)
            code = set(re.findall(r'Eventf\([^,]+,\s*[^,]+,\s*"([A-Za-z]+)"', src))
            rows = set(re.findall(r"^\| `([A-Za-z]+)` \|", read(DOCS / "reference/events.md"), re.M))
            diff("events", code, rows)
        case("every Event reason is in events.md and the reverse", events)

        def reasons():
            code = set(re.findall(r'=\s*"([a-z_]+)"', read(ROOT / "internal/preflight/preflight.go").split("// All lists")[0]))
            code = {c for c in code if c not in ("xfs",)}
            rows = set(re.findall(r"^\| `([a-z_]+)` \|", read(DOCS / "troubleshooting.md"), re.M))
            diff("preflight reasons", code, rows)
        case("every preflight reason is in troubleshooting.md and the reverse", reasons)

        def chart_values():
            paths = values_paths(read(ROOT / "charts/xfsprovisioner/values.yaml"))
            page = read(DOCS / "reference/chart-values.md")
            documented = backticked(page, r"[A-Za-z.]+")
            # a mapping that has children is documented through the children
            leaves = [p for p in paths if not any(q.startswith(p + ".") for q in paths)]
            # resources.requests and resources.limits are documented as one value
            leaves = [p for p in leaves if not re.search(r"\.resources\.(requests|limits)$", p)]
            missing = [p for p in leaves if p not in documented]
            assert not missing, f"values without a line in chart-values.md: {missing}"
        case("every chart value is in chart-values.md", chart_values)

        def tryit():
            text = read(ROOT / "README.md")
            m = re.search(r"<!-- try-it-output:agent-once -->\n```text\n(.*?)```", text, re.S)
            assert m, "the README has no try-it output block"
            want = m.group(1)
            r = run([str(tmp / "agent"), "--once", "--base-path", "/dev/shm"])
            got = re.sub(r"^time=\S+ ", "", r.stderr.strip(), flags=re.M) + f"\nexit {r.returncode}\n"
            assert got == want, f"README output differs.\nREADME:\n{want}\nreal:\n{got}"
        case("the README try-it prints what the README shows", tryit)

        def links():
            bad = []
            files = [ROOT / "README.md", ROOT / "CHANGELOG.md", *DOCS.rglob("*.md")]
            for f in files:
                for target in re.findall(r"\]\(([^)#\s]+)(?:#[^)]*)?\)", read(f)):
                    if re.match(r"^[a-z]+:", target):
                        continue
                    if not (f.parent / target).exists():
                        bad.append(f"{f.relative_to(ROOT)} -> {target}")
            assert not bad, bad
        case("relative links point to files that exist", links)

        def chart():
            base = ["--set", "agent.hostPath=/var/mnt/logs", "--set", "storageClass.parameters.basePath=/var/mnt/logs/scratch"]
            r = run(["helm", "lint", "charts/xfsprovisioner", *base])
            assert r.returncode == 0, r.stdout + r.stderr
            r = run(["helm", "template", "x", "charts/xfsprovisioner", *base])
            assert r.returncode == 0 and "kind: DaemonSet" in r.stdout and "kind: StorageClass" in r.stdout, r.stderr
            r = run(["helm", "template", "x", "charts/xfsprovisioner"])
            assert r.returncode != 0, "rendered without the required values"
            r = run(["helm", "template", "x", "charts/xfsprovisioner", "--set", "agent.hostPath=/var/mnt/logs",
                     "--set", "storageClass.parameters.basePath=/other/dir"])
            assert r.returncode != 0 and "must be inside" in r.stderr, "a base path outside the host path was accepted"
            r = run(["helm", "template", "x", "charts/xfsprovisioner", *base, "--set", "metrics.tls.secretName=m"])
            assert r.returncode == 0 and r.stdout.count("--metrics-tls-cert=") == 2 and r.stdout.count("scheme: HTTPS") == 4, \
                "the TLS value did not reach both programs and their probes"
            assert "metrics-tls" not in run(["helm", "template", "x", "charts/xfsprovisioner", *base]).stdout, "TLS objects without the value"
        case("the chart renders, and refuses missing or inconsistent values", chart)

    suite = ET.Element("testsuite", name="doc_tests", tests=str(len(cases)), failures=str(sum(1 for c in cases if c[1])))
    for n, err in cases:
        tc = ET.SubElement(suite, "testcase", classname="doc_tests", name=n)
        if err:
            ET.SubElement(tc, "failure", message=err[:200]).text = err
    out = ROOT / "results" / "doc_tests.xml"
    junit.write_junit(out, [suite])
    tests, fails = junit.check_junit(out, expect_min_tests=len(cases))
    print(f"{tests} cases, {fails} failed")
    sys.exit(1 if fails else 0)


if __name__ == "__main__":
    main()
