# Install on Talos

How-to. You need a cluster on Talos Linux, Helm 3, and `talosctl`.

## 1. An XFS volume with project quota on every node

The base path must be inside an XFS file system that is mounted with project quota
enforced. On Talos use a user volume (it is mounted at `/var/mnt/<name>`). Set the
project quota option of the volume in the machine configuration; the setting name is
in the Talos documentation of your version. The test cluster of this project uses a
user volume `logs` on a separate disk, and its mount has `prjquota`.

Check on a node (the agent does the same check and says why it fails):

```bash
talosctl -n <node> read /proc/self/mountinfo
```

The line of the volume must have `xfs` and `prjquota` (or `pquota`). The check of the
agent is shown in [troubleshooting](troubleshooting.md).

A volume that is mounted after the pods started leaves those pods on a stale view.
After any change of the volume, restart all pods that use it. The chart passes
`--expected-mountpoint` so the agent notices (`stale_mount`).

Not run: changing the setting of an existing Talos volume while it holds data.

## 2. The namespace

The agent needs `mknod`, `quotactl` and `ioctl` on a host file system, so it runs
privileged. Label its namespace:

```bash
kubectl create namespace xfsprovisioner
kubectl label namespace xfsprovisioner pod-security.kubernetes.io/enforce=privileged
```

The provisioner needs nothing special: non-root, read-only root file system, all
capabilities dropped, seccomp `RuntimeDefault`.

## 3. The chart

```bash
helm upgrade --install xfsprovisioner charts/xfsprovisioner --namespace xfsprovisioner \
  --set agent.hostPath=/var/mnt/logs \
  --set storageClass.parameters.basePath=/var/mnt/logs/scratch
```

The chart refuses a `basePath` that is not inside `agent.hostPath`, and an empty value
of either. All values are in [reference/chart-values.md](reference/chart-values.md).

Look at the result:

```bash
kubectl -n xfsprovisioner get pods
kubectl get nodes -L xfsprovisioner.example/ready
```

Every node that has the volume gets `ready=true` within one interval (30 s by
default). A node that has no such volume: the agent pod does not start (the hostPath
must exist). Limit the agent with `agent.nodeSelector`.

## 4. The base path

The agent never creates the base path (kubelet cannot create directories under
`/var/mnt` either). Make it once on each node, for example with a one-time Job that
mounts the host path, or as part of the Talos configuration. Until it exists the
preflight says `base_missing`.

## Upgrade and remove

`helm upgrade` replaces the pods. Volumes keep their directories and limits (they live
in the kernel). `helm uninstall` leaves the directories and PVs; remove the PVCs first
if you want the directories gone after `orphanTTL`.

From 0.1.0 to 0.2.0 delete the class first, because `volumeBindingMode` cannot be changed:
`kubectl delete storageclass node-scratch`, then `helm upgrade` (it makes the class again, now
pinned, and the new class `node-scratch-any`). PVs and PVCs made by 0.1.0 stay and keep working as
floating volumes ([../CHANGELOG.md](../CHANGELOG.md)).

Run (2026-12-14, Kubernetes 1.37.1, three workers): this upgrade of the released chart with
`helmfile`, on a cluster that had 0.1.0 and no volumes in use. Not run: an upgrade with PVs and
pods of 0.1.0 in use.
