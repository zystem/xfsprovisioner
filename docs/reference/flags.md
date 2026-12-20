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
| `--metrics-addr` | `:9090` | Address of `/metrics`, `/healthz`, `/readyz`. Empty turns the server off. Plain HTTP unless the two flags below are given. |
| `--metrics-tls-cert` | empty (plain HTTP) | Certificate file (PEM) for HTTPS on `--metrics-addr`. Must be given together with `--metrics-tls-key`; one of the two alone stops the program at the start, and so does a file that cannot be read. TLS 1.2 or later. |
| `--metrics-tls-key` | empty (plain HTTP) | Key file (PEM) of that certificate. Both files are read again when their size or modification time changes, so a renewed certificate needs no restart; a file that is unreadable after the first load leaves the last good certificate in use. There is no client certificate check. |
| `--kubeconfig` | in-cluster | Path of a kubeconfig. |
| `--door-addr` | empty (no door) | Address of the door for moving a volume to this node, such as `:8443` (SPEC 6.9). A TLS 1.3 listener; the agent makes its certificate at start and publishes the fingerprint and the port on the Node (`door-fingerprint`, `door-port`). Needs `--door-service-account`, `--rsync` and the right to create `tokenreviews`. Empty means that a move to this node is not possible. |
| `--door-service-account` | empty | `namespace/name` of the ServiceAccount of the agents. Only a pod that runs with it may open the door. Empty means that the door lets nobody in. |
| `--rsync` | `/usr/bin/rsync` | The static rsync of the image, which the door runs for each session. |
| `--move-token-file` | `/var/run/secrets/xfsprovisioner-move/token` | A projected ServiceAccount token with the audience `xfsprovisioner-move`. The agent shows it to the door of the target node when it sends a volume away (SPEC 6.9). The chart mounts it when the door is on. Used only with `--door-addr`. |
| `--door-temp-dir` | `/run/xfsprovisioner/door` | Where the door puts the module configuration of a running session (removed at its end). |
| `--once` | off | Run one preflight on `--base-path`, print it, exit. Exit code 0 only when the node is ready. |

## provisioner

| Flag | Default | Meaning |
|---|---|---|
| `--lease-namespace` | `$POD_NAMESPACE` | Namespace of the Lease. Required. |
| `--lease-name` | `xfsprovisioner` | Name of the Lease. Only the holder works; the others wait. |
| `--workers` | `4` | Parallel syncs. A new PVC may wait up to `ackWait` for the acks. |
| `--enable-move` | `false` | Drive the move of a volume to another node: the annotation `move-to` on the PVC ([use.md](../use.md#move-a-volume-to-another-node-experimental)). Experimental: the agents do not copy the data yet, so a move does not finish by itself. |
| `--metrics-addr` | `:9090` | As for the agent. |
| `--metrics-tls-cert`, `--metrics-tls-key` | empty (plain HTTP) | As for the agent. |
| `--kubeconfig` | in-cluster | Path of a kubeconfig. |
