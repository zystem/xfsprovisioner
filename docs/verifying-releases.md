# Verifying a release

Kind: how-to (for the user). Every release file is signed **keyless** with [cosign](https://github.com/sigstore/cosign):
there is no signing key to steal; the signature says that the file was made by the workflow
`release.yml` of this repository at the tag. Replace `0.1.0` with the version.

## The images

```bash
cosign verify ghcr.io/zystem/xfsprovisioner-agent:0.1.0 \
  --certificate-identity 'https://github.com/zystem/xfsprovisioner/.github/workflows/release.yml@refs/tags/v0.1.0' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The same for `xfsprovisioner-provisioner`. It prints the checks that were done and the signature
payload. Build provenance: `gh attestation verify oci://ghcr.io/zystem/xfsprovisioner-agent:0.1.0 --repo zystem/xfsprovisioner`.

## The chart

```bash
cosign verify ghcr.io/zystem/charts/xfsprovisioner:0.1.0 \
  --certificate-identity 'https://github.com/zystem/xfsprovisioner/.github/workflows/release.yml@refs/tags/v0.1.0' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## The files of the GitHub release

Download a file and its `.sigstore.json` bundle from the release, then:

```bash
cosign verify-blob --bundle xfsprovisioner-agent-linux-amd64.sigstore.json \
  --certificate-identity 'https://github.com/zystem/xfsprovisioner/.github/workflows/release.yml@refs/tags/v0.1.0' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  xfsprovisioner-agent-linux-amd64
sha256sum --check xfsprovisioner-agent-linux-amd64.sha256
```

`cosign verify-blob` prints `Verified OK`. The `.sha256` file is only a checksum for transfer errors; the
signature is what proves the origin. The same for the provisioner binary, the chart `.tgz`, the SBOM
(`xfsprovisioner.spdx.json`, SPDX 2.3) and the VEX document (`xfsprovisioner.openvex.json`, OpenVEX).

## The tag

The tag `v0.1.0` is a signed annotated tag. The public key of the maintainer (`zystem`):

```
zystem@users.noreply.github.com namespaces="git" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHPp5WWSw0xFjlzPEtln90NY8dc7MUvkun/14yTINPM/
```

Save that line as `allowed_signers`, then:

```bash
git -c gpg.format=ssh -c gpg.ssh.allowedSignersFile=allowed_signers tag -v v0.1.0
```

## The build is repeatable

`python3 tools/repro_check.py` in a checkout builds each program twice in two directories and compares
the bytes; CI runs it on every change. To compare a release binary, build the tag with `CGO_ENABLED=0
GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false ./cmd/agent` with the Go version in `go.mod`
and compare `sha256sum`.

## What was run

Not run yet: this page was written before the first release was published; the checks above are run on the
released files right after the release, and the result and the date are written here.
