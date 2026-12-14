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
| `ackWait` | `10s` | How long the provisioner waits for the agents to confirm a new PV, `0` to `2m`. A pinned volume waits for its node only, a floating one for every ready node. It is best effort: after it the PV is bound anyway and the Event `AckMissing` is written. |

## Annotations and labels

| Name | On | Meaning |
|---|---|---|
| `xfsprovisioner.example/size` | PVC | The limit. Default: `requests.storage`. |
| `volume.kubernetes.io/selected-node` | PVC | Set by the scheduler for a `WaitForFirstConsumer` class: the node the first pod is put on. The provisioner removes it when that node is gone or not ready, so that the scheduler chooses again. |
| `xfsprovisioner.example/moved-from` | PV | `<node>:<directory>:<old PV UID>`. Written by a move of a volume to another node (SPEC 5.5, **not built**: today only a hand-made PV has it). The agent of `<node>` does not take the directory with that UID for an orphan while a PV of the add-on has this annotation; it counts it in `xfsprovisioner_kept_volumes`. Remove the annotation to let the normal `orphanTTL` rule remove the directory. A value that is not three non-empty parts keeps nothing. |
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
