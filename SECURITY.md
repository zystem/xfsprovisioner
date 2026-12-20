# Security policy

xfsprovisioner gives a pod a directory with a size limit on the node's disk. Its agent runs privileged on every node and its provisioner can create and delete PVs. A report of a weakness is welcome and is read first.

## Reporting

- Use GitHub's private vulnerability reporting of this repository (Security → Report a vulnerability): <https://github.com/zystem/xfsprovisioner/security/advisories/new>. This policy is also shown at <https://github.com/zystem/xfsprovisioner/security/policy>.
- Do not put details of an unfixed problem into a public issue.
- Say what you saw, on which commit or release, and how to see it again; a failing test is the best report.

## Coordinated disclosure, and the timeframe

- **Acknowledgement** within 7 days of a report; an assessment (confirmed, not reproducible, not a vulnerability) within 14 days.
- **Fix**: a confirmed problem is fixed and tested first. For High and Critical severity the target is a release within 30 days; for the rest, the next release. The reporter is told when the fix is ready.
- **Disclosure**: after the fix is released, or after 90 days from the report if no fix is possible, whichever is first (earlier by agreement). The problem is then described in [CHANGELOG.md](CHANGELOG.md) and in a GitHub security advisory, with the reporter named if they wish.
- **Contact**: the private reporting above is the security contact. GitHub shows those reports to the owner of a personal repository only. When the owner does not answer within 7 days, open a **public issue that holds no details** ("security contact request"). Details of an unfixed problem never go into a public issue.

## What is supported

See [docs/supported-versions.md](docs/supported-versions.md) (<https://github.com/zystem/xfsprovisioner/blob/main/docs/supported-versions.md>). The first release is 0.1.0 (2026-12-12); the latest is 0.2.1 (2026-12-17). In short: the latest release and the head of `main`; a fix is made there.

## What helps a reviewer

- [docs/security.md](docs/security.md) (<https://github.com/zystem/xfsprovisioner/blob/main/docs/security.md>): what the user can and cannot expect, the threat model and the assurance case.
- [docs/security-policies.md](docs/security-policies.md) (<https://github.com/zystem/xfsprovisioner/blob/main/docs/security-policies.md>): secrets, dependencies, findings in the code.
- Tests are the specification: [docs/testing.md](docs/testing.md).
- How the project is run: [GOVERNANCE.md](GOVERNANCE.md).
