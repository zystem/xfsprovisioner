# Governance

xfsprovisioner is a small project with **one maintainer**. This file says how it is run, so that a contributor knows what to expect and a user knows what the controls are.

## Members and roles

| Member | Role | Access to sensitive resources |
|---|---|---|
| `zystem` (the owner of the repository) | maintainer: decides, reviews and merges, makes releases, answers security reports, holds the settings of the repository (branch protection, security settings, Dependabot), the packages and the badge entry | admin of the repository; the CI holds no long-lived secrets of its own |
| contributors | anyone who sends a pull request or an issue | none |

This is the complete list of members with access to sensitive resources; it is changed in this file when a permission is granted or removed. **There is no second maintainer yet.** The project therefore cannot say that it could create issues, accept changes and release within a week if the owner were lost; that is a known gap, and a second maintainer is wanted.

## How the project is run

- **Decisions** are made by the maintainer, in the open: in issues and pull requests, with the reasons in the commit message or in `docs/`.
- **Contributions** come as pull requests and follow [CONTRIBUTING.md](CONTRIBUTING.md).
- **Escalated permissions** (write access, the right to publish releases or packages, access to the settings) are given only to a person who has contributed accepted changes over time or who is known to the owner, who uses two-factor authentication (GitHub requires it of anyone who contributes code), and who has been reviewed by the owner before the permission is granted.
- **Review of changes**: every change to `main` is a pull request that the four required checks (`unit`, `docs`, `loop-xfs`, `images`) must pass. An approval by a person other than the author is **not** enforced: there is one active author, and a rule that demands another person's approval would stop the project.
- **Security reports** go as in [SECURITY.md](SECURITY.md).

## If the maintainer cannot go on

The licence (MIT) lets anyone who has the repository carry on. The CI keeps no secret that a person could lose and the project has no domain name. Taking over the settings needs the repository to be transferred or the owner's account to be handed over.
