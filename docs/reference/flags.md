# Flags

Reference. A test compares this page with `-h` of both programs. Flags are written
with two dashes; Go accepts one or two. A change of a flag needs a restart of the pod.

## agent

| Flag | Default | Meaning |
|---|---|---|
| `--node-name` | `$NODE_NAME` | Name of this node. Required (the chart sets it from the downward API). |
| `--storage-class` | `node-scratch` | The StorageClass whose PVs this agent serves; several names may be separated by commas (the chart passes the pinned and the floating class). Their parameters are read once at start and must be the same. |
| `--base-path` | none | Only with `--once`: the directory to check. |
| `--expected-mountpoint` | not checked | Mount point of the volume that must hold the base path. Detects a pod that started before the volume was mounted (`stale_mount`). |
| `--min-free-percent` | `10` | Least free space of the file system, in percent. `0` turns the check off. Below it the node is not ready (`low_space`); existing volumes are still kept in order. |
| `--interval` | `30s` | Time between full passes. A change of a PV or PVC starts a pass at once. Usage metrics are as old as the last pass. |
| `--label` | `xfsprovisioner.example/ready` | Node label set to `true` or `false`. |
| `--dev-dir` | `/run/xfsprovisioner` | Where a block device node is made when `/dev` has none. Needs `mknod`. |
| `--metrics-addr` | `:9090` | Address of `/metrics`, `/healthz`, `/readyz`. Empty turns the server off. |
| `--kubeconfig` | in-cluster | Path of a kubeconfig. |
| `--once` | off | Run one preflight on `--base-path`, print it, exit. Exit code 0 only when the node is ready. |

## provisioner

| Flag | Default | Meaning |
|---|---|---|
| `--lease-namespace` | `$POD_NAMESPACE` | Namespace of the Lease. Required. |
| `--lease-name` | `xfsprovisioner` | Name of the Lease. Only the holder works; the others wait. |
| `--workers` | `4` | Parallel syncs. A new PVC may wait up to `ackWait` for the acks. |
| `--enable-move` | `false` | Drive the move of a volume to another node: the annotation `move-to` on the PVC ([use.md](../use.md#move-a-volume-to-another-node-experimental)). Experimental: the agents do not copy the data yet, so a move does not finish by itself. |
| `--metrics-addr` | `:9090` | As for the agent. |
| `--kubeconfig` | in-cluster | Path of a kubeconfig. |
