# StorageClass parameters

Reference. `provisioner: xfsprovisioner.example/node-local` (the API group is a
placeholder until the project has a domain). `volumeBindingMode` must be `Immediate`
(anything else is refused with an Event on the PVC), `reclaimPolicy: Delete`,
`allowVolumeExpansion: false`.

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
| `ackWait` | `10s` | How long the provisioner waits for the agents to confirm a new PV, `0` to `2m`. It is best effort: after it the PV is bound anyway and the Event `AckMissing` is written. |

## Annotations and labels

| Name | On | Meaning |
|---|---|---|
| `xfsprovisioner.example/size` | PVC | The limit. Default: `requests.storage`. |
| `xfsprovisioner.example/ready` | Node | `true` when the node can give out volumes. Set by the agent. |
| `ack.xfsprovisioner.example/<node>` | PV | The limit in bytes that the agent of that node applied. Long node names are shortened with a hash. |
| `user.xfsprovisioner.pv` | directory (xattr) | The UID of the PV that owns the directory. Cleanup touches only directories that have it. |
