# Verifying a release

Kind: how-to (for the user). Every release file is signed **keyless** with [cosign](https://github.com/sigstore/cosign):
there is no signing key to steal; the signature says which workflow made it. Replace `0.2.0` with the version.

## Which signer: it changes after 0.2.1

| Releases | Signer of the files, the images and the chart | `cosign` identity |
|---|---|---|
| 0.1.0 to 0.2.1 | `release.yml` of this repository | `https://github.com/zystem/xfsprovisioner/.github/workflows/release.yml@refs/tags/vX.Y.Z` |
| the first release after 0.2.1 | the shared workflow `release-program.yml` of [zystem/ci](https://github.com/zystem/ci), called by `release.yml` | the regular expression `^https://github\.com/zystem/ci/\.github/workflows/release-program\.yml@`, with `--certificate-github-workflow-repository zystem/xfsprovisioner` |

The commands below with `release.yml` and `--repo` are for 0.2.1 and older. For a release made by the shared workflow, with the
issuer `https://token.actions.githubusercontent.com` in both:

```bash
gh attestation verify FILE --repo zystem/xfsprovisioner \
  --signer-workflow zystem/ci/.github/workflows/release-program.yml
gh attestation verify FILE --repo zystem/xfsprovisioner --bundle FILE.intoto.jsonl \
  --signer-workflow zystem/ci/.github/workflows/release-program.yml
gh attestation verify oci://ghcr.io/zystem/xfsprovisioner-agent:X.Y.Z --repo zystem/xfsprovisioner \
  --signer-workflow zystem/ci/.github/workflows/release-program.yml
cosign verify ghcr.io/zystem/charts/xfsprovisioner:X.Y.Z \
  --certificate-identity-regexp '^https://github\.com/zystem/ci/\.github/workflows/release-program\.yml@' \
  --certificate-github-workflow-repository zystem/xfsprovisioner \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
cosign verify-blob --bundle SHA256SUMS.sigstore.json SHA256SUMS \
  --certificate-identity-regexp '^https://github\.com/zystem/ci/\.github/workflows/release-program\.yml@' \
  --certificate-github-workflow-repository zystem/xfsprovisioner \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
sha256sum --check --ignore-missing SHA256SUMS
```

Such a release has one `SHA256SUMS` signed with a bundle (`SHA256SUMS.sigstore.json`) instead of a `.sigstore.json` and a `.sha256` for each
file, one SPDX SBOM named `xfsprovisioner-vX.Y.Z.spdx.json`, and `<file>.intoto.jsonl` for each file. **With `--bundle` the option
`--signer-workflow` is needed:** without it `gh` stopped with `Error: verifying with issuer "sigstore.dev"` (run on 2026-12-24 on 0.2.2).
The same commands for 0.2.1 and older, with `release.yml`, are below.

**Run on 0.2.2 (2026-12-24)**, from a machine with no login to ghcr: `cosign verify-blob` of `SHA256SUMS` with its bundle and the identity of
`release-program.yml`: `Verified OK`; `sha256sum --check --ignore-missing SHA256SUMS` of the agent binary: OK; `gh attestation verify` of the agent
binary, the chart `.tgz` and the VEX document with `--signer-workflow`: exit code 0 each; the same with `--bundle <file>.intoto.jsonl` and no `gh`
login (an empty `GH_CONFIG_DIR`, no token): exit code 0 each; `cosign verify` of both images and of the chart with the identity regular expression: exit
code 0 each; `gh attestation verify oci://ghcr.io/zystem/xfsprovisioner-agent:0.2.2`: exit code 0; the three packages answer an anonymous request
(HTTP 200) and `helm pull oci://ghcr.io/zystem/charts/xfsprovisioner --version 0.2.2` with no login worked (`version` and `appVersion` 0.2.2, with
`LICENSE`); the SBOM is SPDX 2.3 with 57 packages, made by `tools/sbom.py`. The release has 11 assets: `SHA256SUMS`, `SHA256SUMS.sigstore.json`, the
agent and provisioner binaries, the chart, the VEX document, the SBOM, and four `.intoto.jsonl`. **Not run on 0.2.2:** the VEX and SBOM
attestations by `gh attestation verify` with a predicate type, `git tag -v` from a clean machine (run on this one: Good signature), a rebuild from the tag,
an installation of 0.2.2 in a cluster.

## Build provenance, and the level that is claimed

Every released file (both binaries, the chart archive) and both images have a signed build provenance made by GitHub artifact
attestations (`actions/attest-build-provenance`: in the job that built them up to 0.2.1, in the shared workflow `release-program.yml` after that). **The level claimed is SLSA Build L2**: the build
runs in a hosted service and the provenance is signed by that service, not by a step of this project. **Build L3 is not claimed**: it needs
the build in a reusable workflow that the project's own steps cannot change, and that was not set up or checked.

```bash
gh attestation verify oci://ghcr.io/zystem/xfsprovisioner-agent:0.2.0 --repo zystem/xfsprovisioner
echo "exit=$?"
```

```
exit=0
```

It prints nothing when the check passes (run on 2026-12-16 on 0.2.0: no output, exit code 0) and a message and a non-zero exit code when it does not.
For a file, `gh attestation verify <file> --repo zystem/xfsprovisioner`; with the bundle that comes with the release as
`<file>.intoto.jsonl` and no call to GitHub's API for the attestation: `gh attestation verify <file> --repo zystem/xfsprovisioner --bundle <file>.intoto.jsonl`.
The release job of 0.2.1 and older did not run these commands itself. The shared workflow does (`gh attestation verify` of every file and image,
and it stops the release when one fails) and puts the bundles up as release assets; see the section above.

## The images

```bash
cosign verify ghcr.io/zystem/xfsprovisioner-agent:0.2.0 \
  --certificate-identity 'https://github.com/zystem/xfsprovisioner/.github/workflows/release.yml@refs/tags/v0.2.0' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The same for `xfsprovisioner-provisioner`. It prints the checks that were done and the signature
payload. Build provenance: `gh attestation verify oci://ghcr.io/zystem/xfsprovisioner-agent:0.2.0 --repo zystem/xfsprovisioner`.

## The chart

```bash
cosign verify ghcr.io/zystem/charts/xfsprovisioner:0.2.0 \
  --certificate-identity 'https://github.com/zystem/xfsprovisioner/.github/workflows/release.yml@refs/tags/v0.2.0' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## The files of the GitHub release

Download a file and its `.sigstore.json` bundle from the release, then:

```bash
cosign verify-blob --bundle xfsprovisioner-agent-linux-amd64.sigstore.json \
  --certificate-identity 'https://github.com/zystem/xfsprovisioner/.github/workflows/release.yml@refs/tags/v0.2.0' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  xfsprovisioner-agent-linux-amd64
sha256sum --check xfsprovisioner-agent-linux-amd64.sha256
```

`cosign verify-blob` prints `Verified OK`. The `.sha256` file is only a checksum for transfer errors; the
signature is what proves the origin. The same for the provisioner binary, the chart `.tgz`, the SBOM
(`xfsprovisioner.spdx.json`, SPDX 2.3) and the VEX document (`xfsprovisioner.openvex.json`, OpenVEX).

## The tag

The tag `v0.2.0` is a signed annotated tag. The public keys that may sign a tag are those of the two maintainers: `zystem`
(the owner) and `Juliesergienko` (the second maintainer). The principal `*` of the second line matches any identity, so the
check is of the key only. No tag has been signed with the second key yet, and it has not been checked with `git tag -v`: the
first tag she signs must be verified before it is relied on.

```
zystem@users.noreply.github.com namespaces="git" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHPp5WWSw0xFjlzPEtln90NY8dc7MUvkun/14yTINPM/
* namespaces="git" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIB7KC9/qbsWxk9Uhvxkzbp0bP8tr60UZM7a+DdjtddsN
```

Save those lines as `allowed_signers`, then:

```bash
git -c gpg.format=ssh -c gpg.ssh.allowedSignersFile=allowed_signers tag -v v0.2.0
```

## The build is repeatable

`python3 tools/repro_check.py` in a checkout builds each program twice in two directories and compares
the bytes; CI runs it on every change. To compare a release binary, build the tag with `CGO_ENABLED=0
GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false ./cmd/agent` with the Go version in `go.mod`
and compare `sha256sum`.

## What was run

**2026-12-17, on the release 0.2.1**, from a machine with no login to ghcr (`gh` was logged in):

- `cosign verify` of the two images and of the chart: passed for each, with the identity of `release.yml`
  at `refs/tags/v0.2.1`.
- `cosign verify-blob` of both binaries and the chart `.tgz`: `Verified OK` each; `sha256sum --check` of both
  binaries: OK.
- `gh attestation verify` of both images: exit code 0. `gh attestation verify --bundle <file>.intoto.jsonl`
  of both binaries and the chart `.tgz`, with the bundle downloaded from the release: exit code 0 each.
- `git tag -v v0.2.1` with the allowed signers above: `Good "git" signature ... ED25519`.
- `helm pull oci://ghcr.io/zystem/charts/xfsprovisioner --version 0.2.1` with no login: passed.

Later the same day (2026-12-17), on the files of the release downloaded with `gh release download`:

- `cosign verify-blob` of the SBOM and the VEX document, with their `.sigstore.json` bundles and the identity of
  `release.yml` at `refs/tags/v0.2.1`: `Verified OK` each.
- A build again from the tag `v0.2.1` (a clean checkout, Go 1.27.5, `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build
  -trimpath -buildvcs=false`): the same SHA-256 as the released file for both programs (agent `0388789a...`,
  provisioner `04bc44a0...`).
- `gh attestation verify --bundle <file>.intoto.jsonl` for both binaries and the chart `.tgz` with no `gh` login (an empty
  `GH_CONFIG_DIR`, no `GH_TOKEN` or `GITHUB_TOKEN`): exit code 0 each.

The release was installed in the Talos test cluster (`admin@home`) on 2026-12-17 over 0.2.0: `helm upgrade xfsprovisioner
oci://ghcr.io/zystem/charts/xfsprovisioner --version 0.2.1` with the values of the installed release, after a dry run
with `--dry-run=server`; revision 3 `deployed`. The image digests of the running pods (agent `907a4ea8...`, provisioner
`effed81a...`) are the ones `cosign verify` gives for the tag `0.2.1` with the identity of `release.yml` at `refs/tags/v0.2.1`.

**Not run on 0.2.1:** the full end-to-end test on the released images, and an upgrade with volumes in use.

**2026-12-14, on the release 0.2.0**, from a machine with no login to ghcr (`gh` was logged in, which
`gh attestation verify` needs; the release files were downloaded with `gh release download`):

- `cosign verify` of the two images and of the chart: passed for each, with the identity of
  `release.yml` at `refs/tags/v0.2.0`.
- `cosign verify-blob` of both binaries, the chart `.tgz`, the SBOM and the VEX document: `Verified OK`
  each; `sha256sum --check` of both binaries: OK.
- `gh attestation verify` of both images and of the agent binary: exit code 0.
- `git tag -v v0.2.0` with the allowed signers above: `Good "git" signature ... ED25519`.
- `helm pull oci://ghcr.io/zystem/charts/xfsprovisioner --version 0.2.0`: the chart has `version` and
  `appVersion` 0.2.0 and contains `LICENSE`.
- The agent binary was built again from the tag (`git clone --branch v0.2.0`, the command of
  [the build is repeatable](#the-build-is-repeatable), Go 1.27.5): the same SHA-256 as the released file.
- The released chart and images were installed in a cluster, see [testing.md](testing.md).

**Not run on 0.2.0:** `gh attestation verify` of the provisioner binary and of the chart, and a
check with no `gh` login at all.

**2026-12-12, on the release 0.1.0**, from a machine with no login to ghcr:

- `cosign verify` of the two images and of the chart: the checks of the transparency log and of the
  certificate chain passed for each, with the identity of `release.yml` at `refs/tags/v0.1.0`.
- `cosign verify-blob` of both binaries, the chart `.tgz`, the SBOM and the VEX document: `Verified OK`
  each; `sha256` of both binaries equals the `.sha256` file.
- `gh attestation verify` of the agent image and of the agent binary: exit code 0 (the command printed
  nothing here).
- `git tag -v v0.1.0` with the allowed signers above: `Good "git" signature ... ED25519`.
- `helm pull oci://ghcr.io/zystem/charts/xfsprovisioner --version 0.1.0` and `docker pull` of the agent
  image worked with no login; the image prints its usage, the chart renders with the image tags
  `0.1.0` and contains `LICENSE`.

**Not run:** `cosign verify` of the provisioner binary's attestation, the rebuild of the release binary
from the tag ([the build is repeatable](#the-build-is-repeatable) is checked by CI, not by this
comparison), and an installation of the released chart in a cluster.
