# Troubleshooting

How-to, by message. The reasons are the values of `reason` in the agent log, in
`xfsprovisioner_node_ready_reason`, and in the output of `agent --once`.

## Node is not ready (label `false`)

Look at the agent log: `kubectl -n xfsprovisioner logs <agent pod>`.

| Reason | Meaning | What to do |
|---|---|---|
| `base_missing` | The base path does not exist or is not a directory. | Make the directory on the node. The agent never makes it. |
| `not_xfs` | The base path is on another file system. | Set `agent.hostPath` and `basePath` to the XFS volume. |
| `stale_mount` | The volume was mounted after the pod started; the pod sees the directory under the mount point. | Restart the agent pod, and all pods that use the volume. |
| `no_prjquota` | The mount has no enforced project quota (`prjquota` or `pquota`, and not `noquota` or `pqnoenforce`). | Turn project quota on in the Talos volume configuration and remount, then restart the pods. |
| `no_device` | The block device node of the mount was not found and could not be made. | The agent needs `mknod` (privileged), and a writable `--dev-dir`. |
| `probe_failed` | The test directory did not refuse 2 MiB under a 1 MiB limit: the quota is on but not enforced. | Check the mount options on the node. |
| `quota_denied` | `quotactl` or `ioctl` was refused (`EPERM`, `ENOSYS`, `EACCES`). | Run the agent privileged; check that the kernel has XFS quota support. |
| `low_space` | Free space is below `--min-free-percent`. | Free space or add disk. Existing volumes keep working. |
| `ok` | Ready. | Nothing. |

## A PVC stays Pending

`kubectl describe pvc <name>`. If there is a `ProvisioningFailed` Event, its message
says what to change (see [events](reference/events.md)). If there is none, the
provisioner is not running or has no leader: look at `xfsprovisioner_is_leader`.

## A pod stays in ContainerCreating

The directory is not there yet on that node: the agent has not run, or the node is not
ready, or `VolumeFailed` is on the PV. Look at the Events of the PV and the agent log
of that node. The kubelet retries on its own.

## A pod stays Pending with "ReadWriteOncePod ... already in-use"

Another pod uses the PVC. This is the intended behaviour. A Deployment needs
`strategy: Recreate`.

## Writes fail with "No space left on device"

The volume reached its limit. Raise the annotation (see [use](use.md)), or have the app
rotate its files. `df` in the pod shows the limit as the size.

## The limit does not change

Look at the PV annotations `ack.xfsprovisioner.example/<node>`: they show the limit
each agent applied. If the PV has the Event `SizeRefused`, the annotation is invalid or
above `maxVolumeSize`.

## A directory stays after the PVC is gone

It stays for `orphanTTL` (at least 10 minutes). After a restart of the agent the timer
starts again. If it stays longer, look at `xfsprovisioner_reconcile_errors_total` and the
agent log: a directory with another project ID shared with a second directory is never removed.
