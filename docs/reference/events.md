# Events

Reference. All Events are made by the programs; `kubectl describe pvc|pv <name>` shows them.

| Reason | Type | On | Meaning |
|---|---|---|---|
| `Provisioning` | Normal | PVC | The PV was made. |
| `ProvisioningFailed` | Warning | PVC | The claim cannot be served: an access mode that is not allowed (`ReadWriteOncePod`; `ReadWriteOnce` too for a pinned class), not `Filesystem` mode, no storage request, a bad size annotation or a bad StorageClass parameter. The message says which. There is no retry; edit or recreate the PVC. |
| `NodeNotReady` | Warning | PVC | The node that the scheduler chose for a pinned volume does not exist or is not ready for volumes. The provisioner removes the scheduler's choice, so the scheduler picks again; if every node is unfit the pod stays `Pending` and this Event repeats. |
| `AckMissing` | Warning | PVC | No agent on a ready node (for a pinned volume: the agent of its node) confirmed the PV within `ackWait`. The PV is bound anyway; kubelet retries cover a late agent. |
| `VolumeFailed` | Warning | PV | An agent could not make or fix the directory on its node. The message has the node and the error. |
| `MoveStarted` | Normal | PVC | A move to another node was accepted (`move-to`). Only with `--enable-move`. |
| `MoveRefused` | Warning | PVC | The move was not accepted; `move-state` says why (a floating volume, the node it is on, a node that does not exist or is not ready, a PV that is not Bound). |
| `MoveReadyToStop` | Normal | PVC | The data is copied while the pod runs; scale the workload to 0 to finish. |
| `MoveDone` | Normal | PVC | The PV was replaced by one on the target node; scale the workload up. |
| `MoveCancelled` | Normal | PVC | The caller took `move-to` away before the switch, or named another node; the volume stays where it was. |
| `MoveFailed` | Warning | PVC | An agent reported an error (annotation `move-error` on the PV) or the journal of the switch cannot be read. |
| `LimitChanged` | Normal | PV | An agent changed the limit of an existing volume. |
| `SizeRefused` | Warning | PV | The size annotation is not valid or above `maxVolumeSize`. The limit stays at what is set. |

Orphan removal and pruning are logged by the agent, not written as Events (the PV is gone).
