# Making a release

Kind: how-to (for the maintainer). What it makes: the images
`ghcr.io/zystem/xfsprovisioner-agent:X.Y.Z` and `ghcr.io/zystem/xfsprovisioner-provisioner:X.Y.Z`,
the chart `oci://ghcr.io/zystem/charts/xfsprovisioner` version `X.Y.Z`, and a GitHub release with
the two static binaries, the chart, the SBOM and the VEX document, every one signed (`SHA256SUMS` signed, and an attestation for each)
([verifying-releases.md](verifying-releases.md)).

## Steps

1. In one commit on `main` (a pull request, like every change):
   - set `version` and `appVersion` of [../charts/xfsprovisioner/Chart.yaml](../charts/xfsprovisioner/Chart.yaml)
     to `X.Y.Z` (the chart's default image tag is the `appVersion`);
   - in [../CHANGELOG.md](../CHANGELOG.md) rename `## Unreleased` to `## X.Y.Z - DATE` and add a new
     empty `## Unreleased` above it. The text of the section is the release notes, and it must name every
     publicly known vulnerability fixed in the release with its CVE;
   - do the **checks before a release** of [security-policies.md](security-policies.md): open Dependabot
     alerts and advisories are read, `python3 tools/code_checks.py` is clean.
2. Tag that commit with a **signed annotated tag** and push it (this publishes to a public registry and
   cannot be undone cleanly, so it needs the owner's decision):

   ```bash
   git tag -s vX.Y.Z -m "xfsprovisioner X.Y.Z"
   git push origin vX.Y.Z
   ```

   `-s` signs with the SSH key set by `git config gpg.format ssh` and `user.signingkey`; the public key of
   the maintainer is in [verifying-releases.md](verifying-releases.md#the-tag).
3. The workflow [../.github/workflows/release.yml](../.github/workflows/release.yml) has two jobs. The job `build` runs the code checks,
   the document tests, every test on a loop XFS under the race detector with the coverage minimum, and then
   `tools/release.py` in two stages with the steps of the workflow that log in and run `docker push` between them
   (the push is in the workflow so that the OpenSSF Scorecard check Packaging sees it). Together they:
   - check that the tag, `Chart.yaml` and `CHANGELOG.md` agree, and stop before anything is pushed when they do not;
   - build the two static binaries (`go build -trimpath`), the two `FROM scratch` images (with `LICENSE`), the chart
     archive (with `LICENSE`) and copy the VEX document (`vex/xfsprovisioner.openvex.json`) into `build/dist`;
   - push the images (the `docker push` steps, after `--stage build`) and the chart (`--stage chart`, which reads the
     image digests from the registry's answer kept in the local image, `RepoDigests`) with the token of the run
     (`packages: write` for that job only), and upload `build/dist` as the artifact `dist`.

   The job `release` calls the shared workflow `release-program.yml` of zystem/ci (pinned by commit hash) with the files of
   the artifact, the digests of the two images and of the chart, and `sbom-post: tools/sbom_post.py`. It makes the SBOM
   (syft, then `tools/sbom_post.py` writes the SBOM of `tools/sbom.py` over it), a provenance attestation and an SBOM
   attestation for each file with its `<file>.intoto.jsonl`, `SHA256SUMS` signed with cosign, a cosign signature and a
   provenance attestation for the images and the chart, `gh attestation verify` of all of it (a failure stops the
   release), and the GitHub release with the notes from `CHANGELOG.md`. The level is SLSA Build L2: the files are built by
   the job `build`, which is this project's own.
4. **Make the three packages public once**: a package that GitHub creates is private. In the repository's
   packages (`xfsprovisioner-agent`, `xfsprovisioner-provisioner`, `charts/xfsprovisioner`) set the
   visibility to public; until then `helm` and a cluster cannot pull them without a login.
5. Verify the release as a user would, with [verifying-releases.md](verifying-releases.md), from a machine
   with no login, and write the result in that page with the date.

## Try the build without publishing

```bash
python3 -I tools/release.py --version 0.1.0 --no-push
```

`--no-push` builds the binaries and the images and makes the files in `build/dist`, and sends nothing. It stops with `CHANGELOG.md has no section '## 0.1.0' with text` until step 1 is done. Needs
`docker`, `helm` and Go. It prints `built ghcr.io/zystem/xfsprovisioner-agent:0.1.0`, the same for the
provisioner, `packaged xfsprovisioner-0.1.0.tgz (... bytes, with LICENSE)`, `sbom: ... (56 packages)`, the
list of files, and `--no-push: nothing was sent, nothing was signed`.

`--stage build` and `--stage chart` are the two halves that the workflow runs; `--stage all` (the default)
does both and logs in and pushes by itself, for a person; it signs nothing and makes no GitHub release (the shared workflow does).
`--stage chart` stops with `... is missing: run --stage build first` when `build/` has no files. The list of files no longer has
the SBOM (`tools/sbom_post.py` writes it in the release job); `python3 -I tools/sbom_post.py FILE` writes it to a file by hand.

## What was run

**2026-12-11, before the first release:** `tools/release.py --version 0.1.0 --no-push` on a developer
machine (output as above, 56 packages in the SBOM); `tools/repro_check.py` (both programs build to the same
bytes in two directories). 
**2026-12-12, the release 0.1.0** (tag `v0.1.0` on `ab3a791`, signed with the SSH key of `zystem`;
`git tag -v` with the allowed signers: good signature). The workflow `release` ran once, all steps passed
in 7 min 59 s: the code checks, the document tests, every test on a loop XFS under the race detector with
the coverage minimum, `tools/release.py` (push of the two images and the chart, signing, the GitHub release
with 12 assets), and the attestations of the files and of both images. The three packages were public
at once (anonymous pull answered 200; no visibility change was needed). The checks of
[verifying-releases.md](verifying-releases.md) were then run on the released files.
**2026-12-14, the release 0.2.0** (tag `v0.2.0` on `04cf2e5`, signed with the same key; `git tag -v`:
good signature). The workflow `release` passed on the first run; the release has 12 assets; the three
packages were public at once. The checks of [verifying-releases.md](verifying-releases.md) were run on the
released files and passed. Before the tag: `tools/release.py --version 0.2.0 --no-push`, `code_checks.py`
4 of 4, doc tests 10 of 10, no open Dependabot alert.
**2026-12-17, the release 0.2.1** (tag `v0.2.1` on `6c73ed8`, signed with the same key; `git tag -v` with the
allowed signers: good signature). The first release with the `docker push` steps in the workflow (between
`tools/release.py --stage build` and `--stage finish`). The workflow `release` passed on the first run, from
2026-12-16 23:39 UTC for 11 min 24 s; the release has 15 assets, among them the three `.intoto.jsonl` bundles; the
three packages were public at once (an anonymous `helm pull` worked). The checks of
[verifying-releases.md](verifying-releases.md) were run and passed, except those it lists as not run.
Before the tag: no open Dependabot alert and no advisory, `code_checks.py` 4 of 4, doc tests 10 of 10,
`tools/release.py --version 0.2.1 --no-push`. The OpenSSF Scorecard run of 2026-12-17 (00:40 UTC, on `de7c2b5`) gave Packaging 10 and Signed-Releases 8
(3 of the last 3 releases signed; it rises to 10 when the older releases leave the window).
**Not run:** a release that names a vulnerability with a CVE (0.2.0 names GO-2026-7038, which has no CVE
alias in the VEX document).
**2026-12-24, the release 0.2.2** (tag `v0.2.2` on `75ca095`, signed with the same key; `git tag -v`: good signature). The first release through
the shared workflow `release-program.yml` of zystem/ci v0.1.2, with the chart in `images:`, the VEX document in `files:` and `sbom-post` replacing the
SBOM: the run (51644972647) passed at the first try, every job (`build`, `plan`, the three `sign` jobs and `sign, verify, publish`); the release has 11 assets.
The checks of [verifying-releases.md](verifying-releases.md) were run on it and passed, except those it lists as not run. Before the tag: no open
Dependabot alert, `code_checks.py` 5 of 5, doc tests 10 of 10, `tools/release.py --version 0.2.2 --no-push`.
**Not run:** a release that names a vulnerability with a CVE; SLSA Build L3 (the files are built by this project's own job: L2).
