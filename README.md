# xfsprovisioner

[![OpenSSF Best Practices](https://www.bestpractices.dev/projects/18022/badge)](https://www.bestpractices.dev/projects/18022)

Node-local volumes with a hard size limit, for Kubernetes on Talos Linux. A
PersistentVolumeClaim becomes a directory on the node's XFS volume with an XFS
project quota. There is no CSI driver and no data moves between nodes.

Status: version 0.2.1 (2026-12-17). Release files are signed ([docs/verifying-releases.md](docs/verifying-releases.md)). See [docs/testing.md](docs/testing.md) for what was
run and what was not.

## When to use it, and when not

Use it for data that belongs to one node and may be lost with it: logs that a shipper
reads, caches, scratch space. Every volume has a size that the kernel enforces, so a
noisy pod cannot fill the node's disk.

The volume stays on the node where its first pod was scheduled. A pod that moves is
put back on that node, and waits while the node is down; it never gets an empty
directory on another node (that is the floating class `node-scratch-any`, for caches).

Do not use it for data that must follow a pod to another node, must survive the loss of
a node, or must be shared by several pods at once. Use a replicated or network
volume for those. The access mode is `ReadWriteOncePod`, or `ReadWriteOnce` for a pinned volume (pods on its node share it).

## The parts

```text
 PVC (class node-scratch, annotation size=500Mi)
   |
   v
 provisioner (Deployment, 2 replicas, one leader)
   makes a local PV: path <basePath>/<ns>_<pvc>_<uid8>,
   nodeAffinity: node label xfsprovisioner.example/ready=true
                 and, for a class with WaitForFirstConsumer (the default),
                 kubernetes.io/hostname of the node the first pod was put on
   |
   v
 agent (DaemonSet, one pod per node, privileged)
   preflight -> label ready=true|false
   makes the directory, sets project ID and limit, writes an ack on the PV
   removes the directory after the PV is gone (orphanTTL)
```

## Install in a cluster

The chart needs two values: where the XFS volume is mounted on the nodes, and a
directory inside it. On Talos that is a user volume under `/var/mnt/<name>` with
project quota on (see [docs/install.md](docs/install.md) for the volume).

Look at what would be made, without changing anything:

```bash
helm upgrade --install xfsprovisioner oci://ghcr.io/zystem/charts/xfsprovisioner \
  --version 0.2.2 --namespace xfsprovisioner --create-namespace \
  --set agent.hostPath=/var/mnt/logs \
  --set storageClass.parameters.basePath=/var/mnt/logs/scratch \
  --dry-run
```

Then run it without `--dry-run`, label the namespace for privileged pods (the agent
needs `mknod`, `quotactl` and `ioctl` on a host file system), and look at the nodes:

```bash
kubectl label namespace xfsprovisioner pod-security.kubernetes.io/enforce=privileged
kubectl get nodes -L xfsprovisioner.example/ready
```

A node with the label `true` passed the preflight and has finished its first pass. The
chart is not published yet; until then use `charts/xfsprovisioner` from this
repository. Not run: the install from the registry (nothing is published).

Make a volume:

```yaml
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: logs
  annotations:
    xfsprovisioner.example/size: 500Mi   # the limit; requests.storage is not used for it
spec:
  accessModes: [ReadWriteOncePod]
  storageClassName: node-scratch
  resources:
    requests:
      storage: 1Gi
```

## Try it without a cluster (development)

This needs only Go. The agent has a one-shot mode that runs the preflight on a
directory and prints the result. A directory that is not on XFS with project quota is
refused, and the exit code says so:

<!-- try-it:agent-once -->
```bash
go build -o agent ./cmd/agent
./agent --once --base-path /dev/shm
echo "exit $?"
```

It prints (the time stamp is cut):

<!-- try-it-output:agent-once -->
```text
level=INFO msg=preflight reason=not_xfs dev="" size=0 free=0 error="/dev/shm is on \"tmpfs\" (statfs type 0x1021994), not xfs"
exit 1
```

Next: the tests in [docs/testing.md](docs/testing.md) run the same code on a real XFS volume.

## Ways to install

| Way | For | Needs |
|---|---|---|
| Helm chart `charts/xfsprovisioner` | clusters, tests and production | an XFS volume with `prjquota` on every node that should have volumes |
| `tools/cluster_e2e.py` | the development test cluster | kubectl, Go; runs the programs from busybox pods, not from images |
| `agent --once` | a check of one directory | Go |

## Words used

- **base path**: the directory in the XFS volume where the agent makes volume directories.
- **volume**: one directory, with one project ID and one limit.
- **ready**: the node label `xfsprovisioner.example/ready`; `true` means the node can give out volumes now.
- **ack**: an annotation `ack.xfsprovisioner.example/<node>` that an agent writes on the PV after it made the directory.
- **orphan**: a directory with our marker whose PV is gone; it is removed after `orphanTTL`.

## The other documents

Start at [docs/README.md](docs/README.md). By what you want to do:

- **Know**: [how it works](docs/explanation.md), [FAQ](docs/faq.md), [supported versions](docs/supported-versions.md).
- **Install**: [install on Talos](docs/install.md), [production checklist](docs/production-checklist.md).
- **Use**: [use volumes in an app](docs/use.md), [StorageClass parameters](docs/reference/storageclass.md), [chart values](docs/reference/chart-values.md).
- **Watch**: [metrics](docs/reference/metrics.md), [events](docs/reference/events.md).
- **Fix**: [troubleshooting](docs/troubleshooting.md).
- **Contribute**: [testing](docs/testing.md), [SPEC.md](SPEC.md), [changelog](CHANGELOG.md).
