# Contributing

- **Bugs and ideas**: open an issue. **Security problems**: not in an issue; see [SECURITY.md](SECURITY.md).
- **Build and test**: `go build ./...`, then `python3 tools/unit_test.py` (unit tests; writes `results/unit.xml`, the verdict comes from that JUnit file). The file system tests need an XFS with project quota: `sudo python3 tools/loop_xfs_test.py` makes a loop-device XFS for them. `python3 tools/doc_test.py` checks that the documents match the program and the chart. A new developer needs Go (the version in `go.mod`), `python3`, `git`, and for the chart `helm`. How each check works and what was run: [docs/testing.md](docs/testing.md).
- **Coding standard**: `gofmt` and `go vet ./...` clean, the style of the code around the change, and [Effective Go](https://go.dev/doc/effective_go). Enforced on every pull request (`.github/workflows/ci.yml`): `tools/code_checks.py` (gofmt, `go vet`, staticcheck, govulncheck) and every test.
- **Tests**: a change of behaviour comes with a test that fails without it. A fix of a bug comes with a regression test. The tests of the program are never switched off or weakened to make a change pass.
- **Documents**: one kind of page (tutorial, how-to, reference, explanation), a command with what it prints, what was and was not run. `tools/doc_test.py` keeps the pages equal to the program: a new flag, parameter, metric or Event needs its line in its page in the same change.
- **Secrets and findings**: [docs/security-policies.md](docs/security-policies.md).
- **Cryptography**: the project has none of its own and uses no cryptographic primitive.
- **Commits**: a short subject saying what changed and why; [CHANGELOG.md](CHANGELOG.md) is kept for user-visible changes. A pull request is a small change that does one thing.
- **Conduct**: [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md). **Governance and roles**: [GOVERNANCE.md](GOVERNANCE.md).
- **Sign-off (DCO)**: every commit carries a `Signed-off-by: Name <email>` line (`git commit -s`), which says that you have the right to submit the work under the project's license, as in [DCO.md](DCO.md). `.github/workflows/dco.yml` checks every commit of a pull request (bots are exempt); a commit without the line fails it.
- **License**: by contributing you agree that your work is under the MIT license of the project.

## When and how the tests run

- **By you, before a pull request**: `python3 tools/code_checks.py` (gofmt, `go vet`, staticcheck, govulncheck; needs a network the first time), `python3 tools/unit_test.py` (with the race detector), `python3 tools/doc_test.py`; `sudo python3 tools/loop_xfs_test.py --full` runs every test with the file system tests on, under the race detector, and fails below 80% statement coverage of `internal/`.
- **Automatically**: on every push to `main` and every pull request, `ci.yml` runs `unit`, `loop-xfs`, `docs` and `images` (all four are **required** checks of `main`), and `dco.yml` runs `dco`. `weekly.yml` runs the code checks again every week, because new vulnerabilities appear without a change. Dependabot opens pull requests for the workflow actions and the Go modules every week. The end-to-end test on a real cluster, `tools/cluster_e2e.py`, is run by hand ([docs/testing.md](docs/testing.md)).
