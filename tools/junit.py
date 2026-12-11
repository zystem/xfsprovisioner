"""Helpers shared by the tools: run `go test -json` and write JUnit XML."""
import json
import pathlib
import subprocess
import xml.etree.ElementTree as ET


def go_test_to_junit(lines, suite_name):
    """Turn the lines of `go test -json` into a testsuite element."""
    tests = {}
    out = {}
    for line in lines:
        try:
            e = json.loads(line)
        except ValueError:
            continue
        key = (e.get("Package", ""), e.get("Test", ""))
        act = e.get("Action")
        if act == "output":
            out.setdefault(key, []).append(e.get("Output", ""))
        elif act in ("pass", "fail", "skip") and e.get("Test"):
            tests[key] = (act, e.get("Elapsed", 0.0))
    suite = ET.Element("testsuite", name=suite_name)
    n = fail = skip = 0
    for (pkg, name), (act, el) in sorted(tests.items()):
        tc = ET.SubElement(suite, "testcase", classname=pkg, name=name, time=f"{el:.3f}")
        n += 1
        text = "".join(out.get((pkg, name), []))
        if act == "fail":
            fail += 1
            ET.SubElement(tc, "failure", message="failed").text = text
        elif act == "skip":
            skip += 1
            ET.SubElement(tc, "skipped", message=text.strip()[:200])
    suite.set("tests", str(n))
    suite.set("failures", str(fail))
    suite.set("skipped", str(skip))
    return suite


def write_junit(path, suites):
    root = ET.Element("testsuites")
    for s in suites:
        root.append(s)
    pathlib.Path(path).parent.mkdir(parents=True, exist_ok=True)
    ET.ElementTree(root).write(path, encoding="utf-8", xml_declaration=True)


def check_junit(path, expect_min_tests=1):
    """Parse the file; return (tests, failures). A missing or broken file raises."""
    root = ET.parse(path).getroot()
    tests = sum(int(s.get("tests", 0)) for s in root.iter("testsuite"))
    fails = sum(int(s.get("failures", 0)) + int(s.get("errors", 0)) for s in root.iter("testsuite"))
    if tests < expect_min_tests:
        raise RuntimeError(f"{path}: only {tests} tests")
    return tests, fails
