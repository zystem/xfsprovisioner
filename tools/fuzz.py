#!/usr/bin/env python3
"""Runs every native Go fuzz target and writes a JUnit file. The one entry point of fuzzing, the same in every repository:

    python3 -I tools/fuzz.py --seconds N --corpus DIR --crashes DIR --cache DIR --junit FILE

The targets are the `FuzzXxx` functions of the `_test.go` files (a parser of input that the program does not control: SPEC.md,
docs/testing.md). `--seconds` is the time for ALL the targets together; each one gets an equal share and runs alone
(`go test <package> -run '^$' -fuzz '^FuzzXxx$' -fuzztime <share>s`: Go allows one fuzz target for each run).

  --corpus DIR   a folder that outlives the run; `DIR/<target>/` is the fuzz cache of that target (Go keeps what it found in
                 `<FuzzXxx>/` below it). A target is named `<package path>.<FuzzXxx>` with the slashes of the path turned into
                 underscores (`internal_class.FuzzParse`), because two packages may have a target of the same name. When the
                 folder of a target is empty, the regression inputs of the repository (`testdata/fuzz/<FuzzXxx>/` of the
                 package) are copied in. Go has no merge of a corpus: it keeps only
                 the inputs that found new coverage and minimises them itself, so the folder does not grow without end.
  --crashes DIR  each failing input is moved from `testdata/fuzz/<FuzzXxx>/` of the package (where Go writes it) to
                 `DIR/<target>/`, so the checkout stays clean. The regression inputs of the repository are replayed first
                 (`go test -run '^FuzzXxx$'`); a failure there is a failure of the target. Crashes already in DIR are not replayed:
                 they are the output of the run, and a fixed one is committed to `testdata/fuzz/` by a pull request.
  --cache DIR    a folder that outlives the run but may be wiped at any time: the Go build cache (`go-build/`), the module cache
                 (`go-mod/`, which also holds the toolchain that go.mod names) and nothing else; never the corpus. Everything is
                 fetched before the first target runs (`go mod download` and the listing of the targets); a wiped folder only
                 makes the next run slower (Go makes the module cache read-only: a runner that wipes it needs `chmod -R u+w` first). Without the flag Go uses its own default folders.
  --junit FILE   one test case for each target, with the properties seconds_requested, seconds_measured, execs and corpus_files.
                 A failing input, a replay that fails and a hang are failures; a target that did not run is an error.

The exit code is 0 only when no target failed and every target measured at least 90 % of its seconds. `seconds_measured` is the
time that Go itself reports for the fuzzing (its last `elapsed:` line), not the time of the build. A target is killed after its
share plus 5 minutes (a hang: the weekly run of 2026-12-16 found one in ParseSize). There is no network and no token: the
toolchain of go.mod is fetched by `go list` before the fuzzing, and nothing is written outside the given folders and the build
cache. Without the flags the folders are `results/fuzz-corpus`, `results/fuzz-crashes` and the file is `results/fuzz.xml`.
"""
import argparse
import os
import pathlib
import re
import shutil
import subprocess
import sys
import time
import xml.etree.ElementTree as ET

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import junit  # noqa: E402

ROOT = pathlib.Path(__file__).resolve().parent.parent
MIN_SHARE = 0.9  # of its seconds that a target must measure
SLACK = 300  # seconds that a target may take beyond its share before it is a hang


def go(*args, env=None, cwd=ROOT, timeout=None):
    return subprocess.run(["go", *args], cwd=cwd, env=env, capture_output=True, text=True, timeout=timeout)


def toolchain():
    for line in (ROOT / "go.mod").read_text().splitlines():
        if line.startswith("go "):
            return "go" + line.split()[1]
    sys.exit("no go line in go.mod")


def cache_env(env, cache):
    """The environment with the caches of Go under `cache`; `env` as it is when there is no folder."""
    if cache is None:
        return env
    return dict(env, GOCACHE=str(cache / "go-build"), GOMODCACHE=str(cache / "go-mod"))


def targets(env):
    """(package import path, package directory, name) of every fuzz target."""
    listing = go("list", "-f", "{{.ImportPath}} {{.Dir}}", "./...", env=env)
    if listing.returncode != 0:
        sys.exit(listing.stderr)
    out = []
    for line in listing.stdout.splitlines():
        pkg, _, d = line.partition(" ")
        names = go("test", pkg, "-list", "^Fuzz", env=env).stdout.split()
        out += [(pkg, pathlib.Path(d), n) for n in names if re.fullmatch(r"Fuzz\w+", n)]
    return out


def seconds_of(duration):
    """Seconds of a Go duration as the fuzzer prints it: 62s, 1m2s, 1h2m3s, 500ms."""
    total = 0.0
    for num, unit in re.findall(r"(\d+(?:\.\d+)?)(h|ms|m|s)", duration):
        total += float(num) * {"h": 3600, "m": 60, "s": 1, "ms": 0.001}[unit]
    return total


def progress(text):
    """(seconds measured, execs) from the last progress line of `go test -fuzz`; None for what is not there."""
    last = None
    for m in re.finditer(r"fuzz: elapsed: (\S+?),\s+execs: (\d+)", text):
        last = m
    if last is None:
        return None, None
    return seconds_of(last.group(1)), int(last.group(2))


def verdict(cases, seconds_total):
    """The exit code: 0 only when no case failed or errored and each measured at least 90 % of its seconds.
    `cases` is a list of dicts with status ("pass", "fail", "error"), requested and measured."""
    ok = bool(cases)
    for c in cases:
        if c["status"] != "pass" or c["measured"] < MIN_SHARE * c["requested"]:
            ok = False
    if sum(c["requested"] for c in cases) < MIN_SHARE * seconds_total:
        ok = False
    return 0 if ok else 1


def count_files(path):
    return sum(1 for p in path.rglob("*") if p.is_file()) if path.is_dir() else 0


def target_id(pkg, name):
    """The folder name of a target: the path of its package below the module, with the slashes turned into underscores."""
    rel = pkg.split("/", 3)[3] if pkg.count("/") >= 3 else pkg  # github.com/owner/repo/internal/x -> internal/x
    return f"{rel.replace('/', '_')}.{name}"


def seed(corpus, pkg, pkgdir, name):
    """Copy the regression inputs of the repository into an empty folder of the target."""
    if count_files(corpus):
        return
    src = pkgdir / "testdata" / "fuzz" / name
    if src.is_dir():
        dst = corpus / name
        dst.mkdir(parents=True, exist_ok=True)
        for f in src.iterdir():
            if f.is_file():
                shutil.copy2(f, dst / f.name)


def one(pkg, pkgdir, name, share, corpus, crashes, env):
    """Replay, then fuzz one target. Returns the dict of its case."""
    case = {"pkg": pkg, "name": name, "requested": share, "measured": 0.0, "execs": 0, "status": "pass", "text": ""}
    saved = pkgdir / "testdata" / "fuzz" / name
    existed = saved.is_dir()
    before = {p.name for p in saved.iterdir()} if existed else set()
    t0 = time.time()
    replay = go("test", pkg, "-run", f"^{name}$", "-count=1", env=env, timeout=SLACK)
    if replay.returncode != 0:
        case.update(status="fail", text="the replay of the regression inputs failed:\n" + (replay.stdout + replay.stderr)[-3000:])
        return case
    try:
        p = go("test", pkg, "-run", "^$", "-fuzz", f"^{name}$", f"-fuzztime={share}s", f"-test.fuzzcachedir={corpus}",
               env=env, timeout=share + SLACK)
        text, code = p.stdout + p.stderr, p.returncode
    except subprocess.TimeoutExpired as e:
        text = (e.stdout or b"").decode(errors="replace") + (e.stderr or b"").decode(errors="replace")
        code = None
        case.update(status="fail", text=f"hung: no end {SLACK} s after the {share} s of the share\n" + text[-3000:])
    measured, execs = progress(text)
    case["measured"] = measured if measured is not None else (time.time() - t0 if code == 0 else 0.0)
    case["execs"] = execs or 0
    if saved.is_dir():  # what Go wrote for a failing input
        new = [f for f in saved.iterdir() if f.name not in before]
        if new:
            dst = crashes / target_id(pkg, name)
            dst.mkdir(parents=True, exist_ok=True)
            for f in new:
                shutil.move(str(f), dst / f.name)
            case.update(status="fail", text=case["text"] or text[-3000:])
        if not existed and not any(saved.iterdir()):
            saved.rmdir()  # the folder that Go made for the crash
    if code not in (0, None) and case["status"] == "pass":
        case.update(status="fail", text=text[-3000:])
    return case


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--seconds", type=int, default=180, help="time for all the targets together")
    ap.add_argument("--corpus", type=pathlib.Path, default=ROOT / "results" / "fuzz-corpus")
    ap.add_argument("--crashes", type=pathlib.Path, default=ROOT / "results" / "fuzz-crashes")
    ap.add_argument("--cache", type=pathlib.Path, default=None, help="folder for the Go build and module caches (may be wiped)")
    ap.add_argument("--junit", type=pathlib.Path, default=ROOT / "results" / "fuzz.xml")
    ap.add_argument("--only", help="run only the targets whose name contains this")
    a = ap.parse_args()
    env = cache_env(dict(os.environ, GOTOOLCHAIN=toolchain()), a.cache.resolve() if a.cache else None)
    if a.cache:
        for d in ("go-build", "go-mod"):
            (a.cache / d).mkdir(parents=True, exist_ok=True)
        dl = go("mod", "download", env=env)  # all the fetching happens here, before the first target
        if dl.returncode != 0:
            sys.exit(dl.stderr)
    found = [t for t in targets(env) if not a.only or a.only in t[2]]
    if not found:
        sys.exit("no fuzz target found")
    share = max(a.seconds // len(found), 1)
    suite = ET.Element("testsuite", name="fuzz")
    cases = []
    for pkg, pkgdir, name in found:
        corpus = (a.corpus / target_id(pkg, name)).resolve()
        corpus.mkdir(parents=True, exist_ok=True)
        seed(corpus, pkg, pkgdir, name)
        c = one(pkg, pkgdir, name, share, corpus, a.crashes.resolve(), env)
        c["corpus_files"] = count_files(corpus)
        cases.append(c)
        tc = ET.SubElement(suite, "testcase", classname=pkg, name=name, time=f"{c['measured']:.1f}")
        props = ET.SubElement(tc, "properties")
        for k in ("seconds_requested", "seconds_measured", "execs", "corpus_files"):
            v = {"seconds_requested": c["requested"], "seconds_measured": round(c["measured"], 1), "execs": c["execs"],
                 "corpus_files": c["corpus_files"]}[k]
            ET.SubElement(props, "property", name=k, value=str(v))
        if c["status"] == "fail":
            ET.SubElement(tc, "failure", message=f"{name} found a failing input, did not end or did not replay").text = c["text"]
            print(f"FAIL {pkg} {name}\n{c['text'][-2500:]}", flush=True)
        elif c["measured"] < MIN_SHARE * c["requested"]:
            print(f"SHORT {pkg} {name}: measured {c['measured']:.0f} s of {c['requested']} s", flush=True)
        else:
            print(f"PASS {pkg} {name} ({c['measured']:.0f} s, {c['execs']} execs, {c['corpus_files']} corpus files)", flush=True)
    suite.set("tests", str(len(cases)))
    suite.set("failures", str(sum(c["status"] == "fail" for c in cases)))
    junit.write_junit(a.junit, [suite])
    junit.check_junit(a.junit, expect_min_tests=len(found))
    code = verdict(cases, a.seconds)
    print(f"{len(cases)} targets, {sum(c['status'] == 'fail' for c in cases)} failed, "
          f"{sum(c['measured'] for c in cases):.0f} s measured of {a.seconds} s asked; exit {code}")
    sys.exit(code)


if __name__ == "__main__":
    main()
