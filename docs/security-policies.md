# Security policies

Kind: reference (the rules the project follows). The threat model is in [security.md](security.md); reporting is in [../SECURITY.md](../SECURITY.md). **For each rule it says what a tool enforces and what is done by hand; a rule that no tool enforces yet is marked.**

## Secrets and credentials

- **What the project holds.** None in the repository, and none in CI beyond the token of a workflow run (`GITHUB_TOKEN`, short-lived, limited by the `permissions:` of the workflow, `contents: read` by default).
- **What the program takes.** Nothing: it uses the service account token of its pod, which the kubelet rotates.
- **Storing.** Test keys are not needed. GitHub secret scanning and push protection are on for the repository (enforced by GitHub).
- **Access.** Only the owner has admin rights ([../GOVERNANCE.md](../GOVERNANCE.md)). GitHub requires two-factor authentication of contributors.
- **Leak.** A secret that leaks (a key in a commit, a token in a log) is revoked first, then replaced, then the repository is cleaned; the incident is written in [../CHANGELOG.md](../CHANGELOG.md) if it touched a release.

## Findings in dependencies and licences (SCA)

Dependabot opens weekly pull requests for the Go modules and the GitHub Actions (enforced by GitHub). Alerts of the GitHub dependency graph are read by the owner. govulncheck (in `tools/code_checks.py`) fails a change when the code calls a known vulnerable function, and it runs every week as well. Alerts of packages that the code does not call are read by hand.

- **Threshold.** A known vulnerability of **High or Critical** severity (CVSS 7.0 or more) in a dependency that the released program uses is fixed (by an update) within **30 days** of its publication; a **Medium** one before the next release; a **Low** one when the dependency is next updated. When no fix exists or the code path is not reachable, the finding is written in the changelog with the reason.
- **Licences.** A dependency must have a licence that lets the project distribute it under MIT together with it (MIT, BSD, Apache-2.0, ISC, zlib). A copyleft licence on a dependency that is linked into the binary is not taken.
- **Before a release** the maintainer reads the open Dependabot alerts and the security advisories of the repository. A release is not made with a High or Critical finding open.

## Findings in the code (SAST)

`tools/code_checks.py` runs on every change and every week ([../.github/workflows/ci.yml](../.github/workflows/ci.yml), [../.github/workflows/weekly.yml](../.github/workflows/weekly.yml)): gofmt, `go vet`, staticcheck and govulncheck (versions pinned in the file). A finding fails the run.

- **Threshold** (for when a tool is adopted, and for findings of a review or of a report): a **High or Critical** weakness is fixed before the next release and within 30 days; a **Medium** one before the following release; a finding judged a false positive is written down with the reason where the tool's suppressions are kept. A release is not made with a High or Critical finding open.
- **Automatic evaluation** of every change against this policy is done by those four checks: a High or Critical finding (a vulnerability that govulncheck says the code calls, or a staticcheck or vet finding) fails the required `unit` check, so it cannot be merged. A finding judged a false positive is excluded in `tools/code_checks.py` with the reason written next to it; none is excluded now.
