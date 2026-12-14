# Verifying a release

Kind: how-to (for the user). Every release file is signed **keyless** with [cosign](https://github.com/sigstore/cosign):
there is no signing key to steal; the signature says that the file was made by the workflow
`release.yml` of this repository at the tag. Replace `0.2.0` with the version.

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

The tag `v0.2.0` is a signed annotated tag. The public key of the maintainer (`zystem`):

```
zystem@users.noreply.github.com namespaces="git" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHPp5WWSw0xFjlzPEtln90NY8dc7MUvkun/14yTINPM/
```

Save that line as `allowed_signers`, then:

```bash
git -c gpg.format=ssh -c gpg.ssh.allowedSignersFile=allowed_signers tag -v v0.2.0
```

## The build is repeatable

`python3 tools/repro_check.py` in a checkout builds each program twice in two directories and compares
the bytes; CI runs it on every change. To compare a release binary, build the tag with `CGO_ENABLED=0
GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false ./cmd/agent` with the Go version in `go.mod`
and compare `sha256sum`.

## What was run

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
