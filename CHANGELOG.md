# Changelog

## Unreleased

## 0.1.0 - 2026-12-11

First release. Agent (preflight, directories, project quota, orphan cleanup,
`maxFileAge`), provisioner (leader election, acks), metrics and health, Helm
chart, images, documents and document tests.

Release files: the images `ghcr.io/zystem/xfsprovisioner-agent:0.1.0` and
`ghcr.io/zystem/xfsprovisioner-provisioner:0.1.0`, the chart
`oci://ghcr.io/zystem/charts/xfsprovisioner` version 0.1.0, the two static
binaries, an SBOM and a VEX document, all signed; how to verify them is in
`docs/verifying-releases.md`.

Built with Go 1.26.12. No publicly known vulnerability was fixed in this release,
and `govulncheck` reports none that the code calls.
