#!/usr/bin/env python3
"""Tests of the pure parts of tools/fuzz.py (the contract: seconds, verdict, folders). Writes results/fuzz_script_tests.xml."""
import pathlib
import sys
import tempfile
import xml.etree.ElementTree as ET

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import fuzz  # noqa: E402
import junit  # noqa: E402

ROOT = pathlib.Path(__file__).resolve().parent.parent


def case(requested=10, measured=10.0, status="pass"):
    return {"requested": requested, "measured": measured, "status": status}


def t_seconds():
    assert fuzz.seconds_of("62s") == 62 and fuzz.seconds_of("1m2s") == 62 and fuzz.seconds_of("1h2m3s") == 3723
    assert fuzz.seconds_of("500ms") == 0.5


def t_progress():
    text = "fuzz: elapsed: 3s, execs: 10 (3/sec), new interesting: 1\nfuzz: elapsed: 1m2s, execs: 1062780 (3/sec), new interesting: 144"
    assert fuzz.progress(text) == (62.0, 1062780), fuzz.progress(text)
    assert fuzz.progress("no progress here") == (None, None)


def t_verdict():
    assert fuzz.verdict([case(), case()], 20) == 0
    assert fuzz.verdict([case(), case(measured=8.9)], 20) == 1, "a target under 90 % is a failure"
    assert fuzz.verdict([case(), case(measured=9.0)], 20) == 0, "exactly 90 % passes"
    assert fuzz.verdict([case(), case(status="fail")], 20) == 1
    assert fuzz.verdict([case(), case(status="error")], 20) == 1
    assert fuzz.verdict([], 20) == 1, "no case is not a pass"
    assert fuzz.verdict([case(requested=5)], 20) == 1, "the seconds asked for must add up to 90 % of N"


def t_cache_env():
    base = {"A": "1"}
    assert fuzz.cache_env(base, None) == base
    e = fuzz.cache_env(base, pathlib.Path("/c"))
    assert e["GOCACHE"] == "/c/go-build" and e["GOMODCACHE"] == "/c/go-mod" and e["A"] == "1" and "GOCACHE" not in base


def t_target_id():
    assert fuzz.target_id("github.com/zystem/xfsprovisioner/internal/class", "FuzzParse") == "internal_class.FuzzParse"
    assert fuzz.target_id("github.com/zystem/xfsprovisioner/internal/class", "FuzzParse") != \
        fuzz.target_id("github.com/zystem/xfsprovisioner/internal/mountinfo", "FuzzParse")


def t_seed():
    with tempfile.TemporaryDirectory() as d:
        d = pathlib.Path(d)
        pkgdir = d / "pkg"
        (pkgdir / "testdata" / "fuzz" / "FuzzX").mkdir(parents=True)
        (pkgdir / "testdata" / "fuzz" / "FuzzX" / "a").write_text("go test fuzz v1\n")
        corpus = d / "corpus"
        corpus.mkdir()
        fuzz.seed(corpus, "p", pkgdir, "FuzzX")
        assert (corpus / "FuzzX" / "a").is_file(), "an empty folder is seeded"
        (corpus / "FuzzX" / "a").write_text("grown")
        fuzz.seed(corpus, "p", pkgdir, "FuzzX")
        assert (corpus / "FuzzX" / "a").read_text() == "grown", "a folder with files is left as it is"


def main():
    suite = ET.Element("testsuite", name="fuzz_script")
    failed = 0
    tests = [(n[2:], f) for n, f in sorted(globals().items()) if n.startswith("t_") and callable(f)]
    for name, fn in tests:
        tc = ET.SubElement(suite, "testcase", classname="tools/fuzz.py", name=name)
        try:
            fn()
            print(f"PASS {name}")
        except AssertionError as e:
            failed += 1
            ET.SubElement(tc, "failure", message=str(e) or "assertion failed")
            print(f"FAIL {name}: {e}")
    suite.set("tests", str(len(tests)))
    suite.set("failures", str(failed))
    out = ROOT / "results" / "fuzz_script_tests.xml"
    junit.write_junit(out, [suite])
    junit.check_junit(out, expect_min_tests=len(tests))
    print(f"{len(tests)} cases, {failed} failed")
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
