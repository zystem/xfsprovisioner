# Governance

xfsprovisioner is a small project run by two maintainers. This file says how it is run, so that a contributor knows what to expect, a user knows what the controls are, and the project can go on if one of the two cannot.

## Members and roles

| Member | Role | Access to sensitive resources |
|---|---|---|
| `zystem` (the owner of the repository) | maintainer: decides, reviews and merges, makes releases, answers security reports, holds the settings of the repository (branch protection, security settings, Dependabot), the packages and the badge entry | admin of the repository and of its settings and packages; the CI holds no long-lived secrets of its own |
| `Juliesergienko` (collaborator) | second maintainer: reviews and merges pull requests, triages and closes issues, starts a release (a signed tag starts the release workflow) | write access to the repository (the most that a collaborator of a personal repository can have) |
| contributors | anyone who sends a pull request or an issue | none |

This is the complete list of members with access to sensitive resources; it is changed in this file when a permission is granted or removed. The second maintainer has not yet made a change or a release of her own in this repository; the table below says what she can do, as far as GitHub's settings show, and what was not tried.

## How the project is run

- **Decisions** are made by the maintainers, in the open: in issues and pull requests, with the reasons in the commit message or in `docs/`. When the two disagree, the owner decides.
- **Contributions** come as pull requests and follow [CONTRIBUTING.md](CONTRIBUTING.md).
- **Escalated permissions** (write access, the right to publish releases or packages, access to the settings) are given only to a person who has contributed accepted changes over time or who is known to the owner, who uses two-factor authentication (GitHub requires it of anyone who contributes code), and who has been reviewed by the owner before the permission is granted. The owner reviews the list of collaborators when a release is made and removes those who are no longer active.
- **Releases** are made by the release workflow from a signed tag ([docs/releasing.md](docs/releasing.md)); no person holds a signing key of the project: the files are signed keyless, bound to the workflow, and the tag is signed with the SSH key of the maintainer who makes it. The keys that may sign a tag are listed in [docs/verifying-releases.md](docs/verifying-releases.md#the-tag).
- **Review of changes**: every change to `main` is a pull request that the five required checks (`unit`, `docs`, `loop-xfs`, `images`, `dco`) must pass, for administrators too (`enforce_admins`). The maintainers review each other's changes by convention. An approval by a person other than the author is **not** enforced: one maintainer is active, and a rule that demands another person's approval would stop the project when that person is away, so either maintainer can merge a change whose checks pass.
- **Security reports** go as in [SECURITY.md](SECURITY.md).

## If one maintainer cannot go on

The project must be able to create and close issues, accept changes and release a version within a week of the loss of either maintainer. What each one needs, and where it is:

| Task | What it needs | Who can do it |
|---|---|---|
| create and close issues, label and answer | write access | either |
| review and merge a pull request | write access; the five checks pass (the protection of `main`) | either |
| make a release | write access to push a tag; the steps in [docs/releasing.md](docs/releasing.md); the workflow `release.yml` builds and pushes the images and the chart with the token of the run, and the shared workflow `release-program.yml` of zystem/ci signs and publishes with its own identity (the first release this way, 0.2.2, passed on 2026-12-24); the tag is signed with the key of whoever makes it, and her key is already in [the list of signers](docs/verifying-releases.md#the-tag) (added 2026-12-28; not yet checked with a tag she signed), another key is added there by a pull request first | either; **not tried by the second maintainer yet** (a first release by her will show whether the publishing to the registry works with her tag) |
| update the dependencies | Dependabot opens the pull requests; merge them | either |
| change the settings of the repository, the branch protection, the security settings, the packages, give or take access | admin | the owner only (a personal repository has no role between write and owner) |
| read private vulnerability reports | admin or security manager | the owner only; [SECURITY.md](SECURITY.md) says what is done when the owner does not answer |

Nothing else is needed: the CI keeps no secret that a person could lose (it uses the token of each run), the project has no domain name, and the licence (MIT) lets anyone who has the repository carry on.

If the **owner** is the one who cannot go on, the second maintainer carries on with write access as above. Taking over the settings, the packages and the badge entry needs the owner's account to be handed over or the repository to be transferred (Settings → Transfer ownership, which GitHub's succession rules for an account allow); the owner keeps the arrangement for that in a place the second maintainer can reach. Moving the project to an organisation with two owners would remove this single point; that is not planned yet.
