# Supported versions

Reference. "Run" means the tests of [testing](testing.md) passed on it.

| Part | Version | State |
|---|---|---|
| Kubernetes | 1.37.1 | run (e2e, 2026-12-11) |
| Kubernetes | 1.36.1 | spec experiments only (SPEC.md 4.1) |
| Talos Linux | 1.14.2 | run |
| Go | 1.26.12 | build and tests (go.mod, images) |
| Helm | 3.20.0 | `lint` and `template` only |
| File system | XFS with `prjquota` | run |
| Other file systems, other distributions | | not supported, not run |

The chart sets `kubeVersion: >=1.30.0-0`; versions below 1.37 were not run.

## xfsprovisioner versions

| Version | State |
|---|---|
| 0.1.0 (2026-12-11) | the first release; supported, with the head of `main` |

Only the latest release and the head of `main` get fixes ([../SECURITY.md](../SECURITY.md)).
