# Metrics and health

Reference. Both programs serve `/metrics` (Prometheus text), `/healthz` (the process
answers) and `/readyz` on `--metrics-addr` (`:9090`). A test compares this page with
the code.

`/readyz` of the agent is `200` while its loop ran in the last `3 * interval + 30s`
(a pass that hangs on a stuck disk stops it). `/readyz` of the provisioner is `200`
on a standby replica too; use `xfsprovisioner_is_leader` to see which replica works.

Per-volume series are made from the last pass, so they are at most one `--interval`
old, and the series of a removed volume are gone at the next scrape.

## Agent

| Metric | Labels | Meaning |
|---|---|---|
| `xfsprovisioner_volume_used_bytes` | volume, namespace, pvc | Bytes used. |
| `xfsprovisioner_volume_limit_bytes` | volume, namespace, pvc | Hard limit now set. |
| `xfsprovisioner_volume_used_inodes` | volume, namespace, pvc | Inodes used. |
| `xfsprovisioner_volume_requested_limit_bytes` | volume, namespace, pvc | What the PVC asks for. Differs from the limit for a short time, or when the request was refused. |
| `xfsprovisioner_volume_over_limit` | volume, namespace, pvc | `1` when the usage is above the limit (the limit was lowered). |
| `xfsprovisioner_volume_unused_seconds` | volume, namespace, pvc | Seconds since a pod on this node used the volume (since the agent first saw it, if never). Absent when unknown. |
| `xfsprovisioner_orphan_dirs` | none | Directories whose PV is gone, waiting for `orphanTTL`. |
| `xfsprovisioner_orphan_dir_age_seconds` | none | Age of the oldest one; `0` when none. |
| `xfsprovisioner_kept_volumes` | none | Directories kept as rollback copies of volumes that moved to another node: a PV of the add-on names them in `moved-from`. They are not orphans and nothing removes them until that annotation goes. |
| `xfsprovisioner_kept_volume_age_seconds` | none | Seconds since this agent first saw the oldest one (a restart starts the count anew); `0` when none. |
| `xfsprovisioner_orphans_removed_total` | none | Orphan directories removed. |
| `xfsprovisioner_files_pruned_total` | none | Files removed by `maxFileAge`. |
| `xfsprovisioner_node_ready` | none | `1` when the node label is `true`. |
| `xfsprovisioner_node_ready_reason` | reason | `1` for the reason of the last preflight (see [troubleshooting](../troubleshooting.md)), `0` for the others. |
| `xfsprovisioner_fs_size_bytes` | none | Size of the file system. |
| `xfsprovisioner_fs_free_bytes` | none | Free bytes. |
| `xfsprovisioner_overcommit_ratio` | none | Sum of the limits divided by the file system size. Above 1 the volumes together may use more than the disk has. |
| `xfsprovisioner_quota_errors_total` | reason (`no_quota`, `enospc_probe`) | Preflights that failed on the quota. |
| `xfsprovisioner_reconcile_duration_seconds` | none | Histogram of the duration of one pass. |
| `xfsprovisioner_reconcile_errors_total` | none | Volumes that failed in a pass. |
| `xfsprovisioner_last_pass_timestamp_seconds` | none | Unix time of the last finished pass. |

## Provisioner

| Metric | Labels | Meaning |
|---|---|---|
| `xfsprovisioner_provision_total` | result (`created`, `refused`, `error`) | PVCs handled. |
| `xfsprovisioner_ack_wait_seconds` | none | Histogram of the time waited for acks. |
| `xfsprovisioner_ack_missing_nodes` | none | Nodes without an ack after the wait, summed. |
| `xfsprovisioner_is_leader` | none | `1` while this replica holds the lease. |

## Alerts to start with

Not run in a drill (see [testing](../testing.md)); these are examples.

| Alert | Expression |
|---|---|
| Volume nearly full | `xfsprovisioner_volume_used_bytes / xfsprovisioner_volume_limit_bytes > 0.8` |
| Node not ready | `xfsprovisioner_node_ready == 0` |
| Overcommitted | `xfsprovisioner_overcommit_ratio > 1` |
| Limit not applied | `xfsprovisioner_volume_requested_limit_bytes != xfsprovisioner_volume_limit_bytes` for 5 minutes |
| Orphan too old | `xfsprovisioner_orphan_dir_age_seconds > 1800` |
| Agent loop stuck | `time() - xfsprovisioner_last_pass_timestamp_seconds > 300` |
| No leader | `sum(xfsprovisioner_is_leader) == 0` |
