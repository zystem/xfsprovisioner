# StorageClass parameters

Reference. `provisioner: xfsprovisioner.example/node-local` (the API group is a
placeholder until the project has a domain), `reclaimPolicy: Delete`,
`allowVolumeExpansion: false`. The `volumeBindingMode` decides where the volume lives:
see [Binding mode](#binding-mode-pinned-and-floating) below.

The agents read the parameters once at start, so **a change needs a restart of the
agent pods**. The provisioner reads them at each PVC. An unknown parameter is an
error, not ignored.

| Parameter | Default | Meaning |
|---|---|---|
| `basePath` | required | Absolute, clean path inside the XFS volume, the same on all nodes. The agent never creates it. |
| `mode` | `0770` | Octal permissions of each volume directory, at most `0777`. `0777` is dangerous: the directory mode is the only isolation between volumes. |
| `uid` | `0` | Owner of each directory. |
| `gid` | `0` | Group of each directory. |
| `maxVolumeSize` | `50%` | Largest size an annotation may ask for: a quantity (`10Gi`) or a percent of the file system (`50%`). |
| `orphanTTL` | `15m` | How long a directory without a PV is kept. Minimum `10m`. A restart of the agent starts the timer anew. |
| `maxFileAge` | not set | When set (minimum `1h`), files older than this are removed from volumes that no pod on the node has used for 10 minutes. Not set means files are never removed. |
| `movePasses` | `2` | The move of a volume to another node (not finished, see [use.md](../use.md#move-a-volume-to-another-node-experimental)): how many copy passes run while the pod is still running, `1` to `10`. |
| `moveQuiet` | `15s` | The move: how long no pod may use the volume before the last pass, `1s` to `10m`. |
| `rollbackTTL` | `24h` | The move: how long the old directory is kept as a rollback copy after the move (minimum `10m`). The provisioner removes `moved-from` from the PV then, and the old node's `orphanTTL` starts. |
| `moveBandwidth` | not set | The move: the most bytes per second the copy may send (a size such as `50Mi`). Not set means no limit. |
| `ackWait` | `10s` | How long the provisioner waits for the agents to confirm a new PV, `0` to `2m`. A pinned volume waits for its node only, a floating one for every ready node. It is best effort: after it the PV is bound anyway and the Event `AckMissing` is written. |

## Annotations and labels

| Name | On | Meaning |
|---|---|---|
| `xfsprovisioner.example/size` | PVC | The limit. Default: `requests.storage`. A size above 1 PiB is refused, in every way of writing it (`1E` is refused as `1000000000000000000` is). |
| `volume.kubernetes.io/selected-node` | PVC | Set by the scheduler for a `WaitForFirstConsumer` class: the node the first pod is put on. The provisioner removes it when that node is gone or not ready, so that the scheduler chooses again. |
| `xfsprovisioner.example/moved-from` | PV | `<node>:<directory>:<old PV UID>`. Written by a move of a volume to another node (SPEC 5.5, experimental). The agent of `<node>` does not take the directory with that UID for an orphan while a PV of the add-on has this annotation; it counts it in `xfsprovisioner_kept_volumes`. Remove the annotation to let the normal `orphanTTL` rule remove the directory. A value that is not three non-empty parts keeps nothing. |
| `xfsprovisioner.example/move-to` | PVC | The node to move the volume to ([use.md](../use.md#move-a-volume-to-another-node-experimental)). Set by the caller; removing it before the switch cancels the move. Only with `--enable-move`. |
| `xfsprovisioner.example/move-state` | PVC (and PV) | `copying`, `ready-to-stop`, `final-copy`, `switching`, `done` or `failed: <reason>`. Written by the provisioner. A failed move stays failed until `move-to` is removed. |
| `xfsprovisioner.example/move-confirm` | PVC | Set by the caller after `done`: drops the rollback copy at once. The provisioner removes it. |
| `xfsprovisioner.example/move-journal` | PVC | The new PV as JSON, written before the old PV is replaced; removed at `done`. |
| `xfsprovisioner.example/move-incoming` | PV | Written by the agent of the target node: the incoming directory (marker `incoming:<old PV UID>`, with the limit of the volume) exists and the door lets the source in. A directory with that marker is not an orphan while the move runs; after a cancel it waits for `orphanTTL`. |
| `xfsprovisioner.example/door-fingerprint`, `door-port` | Node | The SHA-256 fingerprint (hex) of the certificate of the door of that node and its port; the address is the internal IP. Written by the agent started with `--door-addr`. |
| `xfsprovisioner.example/move-target` | PV | The accepted target node of a running move. Written by the provisioner for the agents. |
| `xfsprovisioner.example/moved-at` | PV | When the PV was replaced by a move (RFC 3339); `rollbackTTL` counts from it. |
| `xfsprovisioner.example/move-passes-done`, `move-source-idle`, `move-final-done`, `move-error` | PV | Signals that the agents write during a move: finished passes, the time since no pod uses the volume, the last pass is finished, a reason to fail. The provisioner reads them and clears them when a move starts or stops. The agents do not write them yet. |
| `xfsprovisioner.example/node` | PV | The node a pinned volume belongs to. Only that agent makes the directory and writes the ack. A PV without it floats. |
| `xfsprovisioner.example/ready` | Node | `true` when the node can give out volumes. Set by the agent. |
| `ack.xfsprovisioner.example/<node>` | PV | The limit in bytes that the agent of that node applied. Long node names are shortened with a hash. |
| `user.xfsprovisioner.pv` | directory (xattr) | The UID of the PV that owns the directory. Cleanup touches only directories that have it. |

## Binding mode: pinned and floating

| `volumeBindingMode` | Class made by the chart | The volume |
|---|---|---|
| `WaitForFirstConsumer` | `node-scratch` | **Pinned.** It is made on the node where the scheduler puts the first pod, and the PV can be used only there. A pod that is rescheduled goes back to that node, or stays `Pending` while the node is down or not ready. |
| `Immediate` | `node-scratch-any` | **Floating.** Every ready node has a directory for it, and a pod gets an empty directory on the node where it runs. Data does not follow the pod. |

Both classes of one install use the same parameters (the agent refuses to start when
they differ). The mode of an existing class cannot be changed: Kubernetes does not
allow it.
