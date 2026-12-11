# Events

Reference. All Events are made by the programs; `kubectl describe pvc|pv <name>` shows them.

| Reason | Type | On | Meaning |
|---|---|---|---|
| `Provisioning` | Normal | PVC | The PV was made. |
| `ProvisioningFailed` | Warning | PVC | The claim cannot be served: not `ReadWriteOncePod`, not `Filesystem` mode, no storage request, a bad size annotation, a bad StorageClass parameter, or `volumeBindingMode` is not `Immediate`. The message says which. There is no retry; edit or recreate the PVC. |
| `AckMissing` | Warning | PVC | No agent on a ready node confirmed the PV within `ackWait`. The PV is bound anyway; kubelet retries cover a late agent. |
| `VolumeFailed` | Warning | PV | An agent could not make or fix the directory on its node. The message has the node and the error. |
| `LimitChanged` | Normal | PV | An agent changed the limit of an existing volume. |
| `SizeRefused` | Warning | PV | The size annotation is not valid or above `maxVolumeSize`. The limit stays at what is set. |

Orphan removal and pruning are logged by the agent, not written as Events (the PV is gone).
