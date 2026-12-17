# Making a release

Kind: how-to (for the maintainer). What it makes: the images
`ghcr.io/zystem/xfsprovisioner-agent:X.Y.Z` and `ghcr.io/zystem/xfsprovisioner-provisioner:X.Y.Z`,
the chart `oci://ghcr.io/zystem/charts/xfsprovisioner` version `X.Y.Z`, and a GitHub release with
the two static binaries, the chart, the SBOM and the VEX document, every one signed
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
3. The workflow [../.github/workflows/release.yml](../.github/workflows/release.yml) runs the code checks,
   the document tests, every test on a loop XFS under the race detector with the coverage minimum, and
   then `tools/release.py` in two stages with the steps of the workflow that log in and run `docker push`
   between them (the push is in the workflow so that the OpenSSF Scorecard check Packaging sees it). Together
   they:
   - checks that the tag, `Chart.yaml` and `CHANGELOG.md` agree, and stops before it pushes anything when
     they do not;
   - builds the two static binaries (`go build -trimpath`) and their SHA-256, builds the two `FROM scratch`
     images (with `LICENSE`), packages the chart (with `LICENSE`), writes the SBOM (`tools/sbom.py`) and
     copies the VEX document (`vex/xfsprovisioner.openvex.json`);
   - pushes the images (the `docker push` steps of the workflow, after `--stage build`) and the chart
     (`--stage finish`) with the token of the run (`packages: write` for that job only); `--stage finish`
     reads the image digests from the registry's answer kept in the local image (`RepoDigests`);
   - signs the images, the chart and each file with cosign (keyless), and makes the GitHub release with the
     files and the `*.sigstore.json` bundles;
   - the next steps make build provenance attestations for the binaries, the chart and the images.
4. **Make the three packages public once**: a package that GitHub creates is private. In the repository's
   packages (`xfsprovisioner-agent`, `xfsprovisioner-provisioner`, `charts/xfsprovisioner`) set the
   visibility to public; until then `helm` and a cluster cannot pull them without a login.
5. Verify the release as a user would, with [verifying-releases.md](verifying-releases.md), from a machine
   with no login, and write the result in that page with the date.

## Try the build without publishing

```bash
python3 -I tools/release.py --version 0.1.0 --no-push
```

`--no-push` builds the binaries and the images and makes the files in `build/dist`, and sends and signs
nothing. It stops with `CHANGELOG.md has no section '## 0.1.0' with text` until step 1 is done. Needs
`docker`, `helm` and Go. It prints `built ghcr.io/zystem/xfsprovisioner-agent:0.1.0`, the same for the
provisioner, `packaged xfsprovisioner-0.1.0.tgz (... bytes, with LICENSE)`, `sbom: ... (56 packages)`, the
list of files, and `--no-push: nothing was sent, nothing was signed`.

`--stage build` and `--stage finish` are the two halves that the workflow runs; `--stage all` (the default)
does both and logs in and pushes by itself, for a person. `--stage finish` stops with `... is missing: run
--stage build first` when `build/` has no files.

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
