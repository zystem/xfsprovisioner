# Security

Kind: explanation (what to expect and why). Rules for secrets and findings are in [security-policies.md](security-policies.md); reporting is in [../SECURITY.md](../SECURITY.md).

## What the user can expect

- A volume is a directory with an XFS project quota. The quota is enforced by the kernel; a write past the limit fails with `ENOSPC`. The agent proves this on every start with a probe (`preflight`, [troubleshooting.md](troubleshooting.md)).
- A volume directory is owned by `uid:gid` and has `mode` from the StorageClass (default `0770`, owner root). The directory mode is the only isolation between volumes on one node; a pod runs with the `fsGroup` or user that the owner chose.
- The program removes only directories that carry its marker (`user.xfsprovisioner.pv`) and whose PV no longer exists, after a timer and a live check against the API server. It never touches other directories.
- Data never leaves the node. There is no network protocol between the parts: the provisioner and the agents meet through the Kubernetes API (PVs, node labels, annotations).

## What the user cannot expect

- **No encryption, no replication, no backup.** A lost node is lost data.
- **No isolation from the node's root.** Anyone with root on the node reads every volume.
- **No authentication of the metrics port, and plain HTTP by default.** `/metrics`, `/healthz` and `/readyz` are served on `:9090` (`--metrics-addr`) without a login. They are plain HTTP unless a certificate is given (`--metrics-tls-cert` and `--metrics-tls-key`, chart value `metrics.tls.secretName`): then they are HTTPS with TLS 1.2 or later, which keeps the data from being read or changed on the way, but still lets anyone who can reach the port read it (there is no client certificate check). Restrict the port with a NetworkPolicy, or switch it off with an empty address.
- **The agent is privileged** (chart value `agent.privileged`, default on) because it needs `CAP_SYS_ADMIN`-class access for `quotactl` and a device node for the XFS block device.

## Assets, actors and the threat model

| Asset | Threat | Control |
|---|---|---|
| Other directories on the volume (not made by the program) | removal by cleanup | removal needs the marker, and a PV UID that is in no PV; a project ID outside the agent's range is refused; `os.Root` keeps every operation inside the base directory |
| Data of a volume | removal by a mistaken cleanup (an empty or stale list of PVs) | live API `List` before every removal; the orphan timer lives in memory and restarts after a restart of the agent |
| Files outside the base directory | a crafted name or symlink | names are built from checked parts (`volume.DirName`) and resolved through `os.Root`; a name with a path separator is refused |
| The node's other disk space | a volume with no limit | a size is required, there is a maximum in the class, and `preflight` fails when the quota is not enforced |
| The cluster | a request that makes a PV on a node that cannot enforce quota | the node label `ready=true` is set only after `preflight` passes, and the PV is pinned to labelled nodes |
| The API server | too wide a role | the ClusterRoles are the least that works ([reference/chart-values.md](reference/chart-values.md), `templates/rbac.yaml`) |
| A user of PVCs | picking another tenant's volume | a PV is bound to one PVC (`claimRef`; the PVC is namespaced, and with `ReadWriteOnce` only pods of its own namespace share it); the directory name holds namespace and PVC |

Actors: a user who can create PVCs (untrusted for the size and the class, trusted by Kubernetes RBAC to use them), the cluster administrator (trusted), a pod on the node (untrusted; sees only its own mount), an attacker on the network (can reach `:9090`).

## Secure design

- **No secrets.** The program holds no password, key or token of its own; it uses the service account token of its pod ([security-policies.md](security-policies.md)).
- **No shell, no command lines.** The agent calls `ioctl` and `quotactl` directly; it starts no program (`xfs_quota` and `xfs_io` are not used).
- **Least privilege where it is possible.** The provisioner runs as non-root with a read-only root file system and all capabilities dropped. The agent is privileged only because the kernel interface needs it.
- **Failure closes.** A node that fails `preflight` is not labelled ready, so no new PV is placed on it; an existing volume is left alone.
- **Input checks.** Sizes, names, modes and project IDs are validated before use (`internal/class`, `internal/volume`); the tests include refusals.

## Assurance case

The claim: *a volume is created inside the base directory with a kernel-enforced limit, and only the owner's volumes are ever removed.*

1. **Limit is enforced.** The preflight probe writes 2 MiB under a 1 MiB project quota and requires `ENOSPC` (`internal/preflight`); the file system tests repeat this for volumes (`internal/volume`, run on a loop XFS in CI: job `loop-xfs`).
2. **Creation stays inside the base.** All paths are resolved through `os.Root` (Go 1.24+ traversal-safe), names come from `DirName`, and tests cover bad names.
3. **Removal is owner-checked.** `Remove` needs the marker to equal the PV UID, refuses the probe project, and refuses to lift a limit that another directory still uses; tests `TestRemoveRefusesWrongOwnerAndNoMarker` and the orphan tests in `internal/agent`.
4. **Cleanup cannot act on stale data.** The agent re-lists PVs from the API server before removal (`TestOrphanIsKeptWhenTheAPIServerStillHasThePV`).
5. **Checks on every change.** `tools/code_checks.py` runs gofmt, `go vet`, staticcheck and govulncheck; the tests run under the race detector; the file system tests run on a loop XFS and the statement coverage of `internal/` must be at least 80%.
6. **Known gaps.** No fuzz tests, no signed releases yet ([security-policies.md](security-policies.md)).

## Dependencies

Go modules pinned in `go.mod`/`go.sum` (Kubernetes client libraries, `golang.org/x/sys`, `prometheus/client_golang`) and the `golang:1.26.12` build image. The final images are `FROM scratch` with one static binary. Dependabot opens weekly pull requests for the Go modules and the workflow actions.
