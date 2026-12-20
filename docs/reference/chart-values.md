# Chart values

Reference for `charts/xfsprovisioner/values.yaml`. A test fails when a value has no
line here. "Required" means the chart refuses to render without it.

| Value | Default | Meaning |
|---|---|---|
| `image.registry` | `ghcr.io/zystem` | Prefix of both images. |
| `image.tag` | chart `appVersion` | Image tag; pin a digest (`0.1.0@sha256:...`) in production. |
| `image.pullPolicy` | `IfNotPresent` | |
| `image.pullSecrets` | `[]` | |
| `storageClass.create` | `true` | Make the pinned StorageClass (`WaitForFirstConsumer`). |
| `storageClass.name` | `node-scratch` | The pinned class. Also passed to the agents as `--storage-class`. |
| `storageClass.isDefault` | `false` | Mark it as the default class. Think twice: a PVC without a class then needs the annotation. |
| `storageClass.parameters.basePath` | required | See [storageclass.md](storageclass.md). Must be inside `agent.hostPath`. |
| `storageClass.parameters.mode` | `0770` | |
| `storageClass.parameters.uid` | `0` | |
| `storageClass.parameters.gid` | `0` | |
| `floatingStorageClass.create` | `true` | Make the second, floating class (`Immediate`) with the same parameters. |
| `floatingStorageClass.name` | `node-scratch-any` | Its name; passed to the agents after `storageClass.name`. |
| `agent.hostPath` | required | Where the XFS volume is mounted on the node; mounted at the same path in the pod. |
| `agent.interval` | `30s` | `--interval`. |
| `agent.minFreePercent` | `10` | `--min-free-percent`. |
| `agent.privileged` | `true` | The agent needs `mknod`, `quotactl`, `ioctl`. `false` has not been run. |
| `agent.resources` | 20m / 32Mi, limit 128Mi | |
| `agent.nodeSelector` | `{}` | Limit the agent to nodes that have the volume. |
| `agent.tolerations` | `Exists` | The agent runs on every node, tainted ones too. |
| `agent.priorityClassName` | `system-node-critical` | |
| `agent.podAnnotations` | `{}` | |
| `agent.door.enabled` | `false` | Open the door for moving a volume to this node (`--door-addr`, a `hostPort`, and the right `tokenreviews` / `create` for the agents). Experimental. The same agent sends a volume away when it moves (it mounts a projected token with the audience `xfsprovisioner-move` for that). |
| `agent.door.port` | `8443` | The port of the door, on the node (`hostPort`). Any pod that can reach the node can connect; a connection must carry a token of the agents' ServiceAccount and pass the checks of [the move](../use.md#move-a-volume-to-another-node-experimental). |
| `provisioner.replicas` | `2` | One leader works, the others wait. |
| `provisioner.workers` | `4` | `--workers`. |
| `provisioner.enableMove` | `false` | `--enable-move`: drive the move of a volume to another node. Experimental. |
| `provisioner.resources` | 10m / 32Mi, limit 128Mi | |
| `provisioner.nodeSelector` | `{}` | |
| `provisioner.tolerations` | `[]` | |
| `provisioner.podAnnotations` | `{}` | |
| `metrics.port` | `9090` | Port of `/metrics`, `/healthz`, `/readyz` of both programs. |
| `metrics.tls.secretName` | empty (plain HTTP) | Name of a Secret in the release's namespace with the keys `tls.crt` and `tls.key` (the kind that cert-manager or `kubectl create secret tls` makes). Set: both programs get the two flags `--metrics-tls-*`, the Secret is mounted read-only, and the liveness and readiness probes use HTTPS (the kubelet does not check the certificate). A scraper must trust the certificate and name a host it covers. A renewed Secret is picked up without a restart; a change of this value restarts the Pods. |
| `nameOverride` | empty | Name of the objects. |

A change of a value that is read by the agent at start (the StorageClass parameters)
needs `kubectl -n <ns> rollout restart daemonset/<name>-agent`.
