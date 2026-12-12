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
   then `tools/release.py`, which:
   - checks that the tag, `Chart.yaml` and `CHANGELOG.md` agree, and stops before it pushes anything when
     they do not;
   - builds the two static binaries (`go build -trimpath`) and their SHA-256, builds the two `FROM scratch`
     images (with `LICENSE`), packages the chart (with `LICENSE`), writes the SBOM (`tools/sbom.py`) and
     copies the VEX document (`vex/xfsprovisioner.openvex.json`);
   - pushes the images and the chart with the token of the run (`packages: write` for that job only);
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

## What was run

**2026-12-11, before the first release:** `tools/release.py --version 0.1.0 --no-push` on a developer
machine (output as above, 56 packages in the SBOM); `tools/repro_check.py` (both programs build to the same
bytes in two directories). **Not run:** the publishing steps, until the first tag is pushed; see the end of
[verifying-releases.md](verifying-releases.md) for what was run after it.
