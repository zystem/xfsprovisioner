# How it works

Explanation. For the full design with the reasons see [SPEC.md](../SPEC.md).

## Why not hostPath, why not a CSI driver

A `hostPath` volume has no size limit: one pod can fill the disk of the node and take
the others down. A CSI driver for local volumes is a large piece of software for a
small need. XFS has project quotas: a directory tree gets a project ID and the kernel
refuses writes past a limit. Kubernetes has `local` PVs that pin a pod to a node. This
project joins the two with a small controller and a node agent.

## Provision

The provisioner (one leader of several replicas) watches PVCs of the class and makes a
`local` PV, already bound to the claim. The path is
`<basePath>/<namespace>_<pvc>_<first 8 characters of the PV UID>`. The PV can only be
used on nodes with the label `xfsprovisioner.example/ready=true`.

What else the PV says depends on the `volumeBindingMode` of the class. With
`WaitForFirstConsumer` (the class `node-scratch`) the provisioner waits until the
scheduler has chosen a node for the first pod (the annotation
`volume.kubernetes.io/selected-node` on the PVC), checks that the node is ready, and
adds `kubernetes.io/hostname = <that node>` to the node affinity of the PV. The volume
is then **pinned**: only that node can run a pod that uses it, and only the agent of
that node makes the directory. If the node is not ready the provisioner removes the
scheduler's choice and the scheduler picks again. With `Immediate` (the class
`node-scratch-any`) the PV has no node in it, every ready node makes a directory, and
the volume **floats**: a pod gets an empty directory wherever it runs. Floating
volumes exist for caches; they look like ordinary volumes but do not keep data across
a move, so they are not the default. The capacity of the
PV is the request of the PVC, because the PV controller does not bind a PV that is
smaller than the request; the real limit is the annotation.

Every agent sees the PV and makes the directory on its own node: it writes the owner
marker, sets the project ID with `PROJINHERIT` (so sub-directories belong to the same
project) through `ioctl`, and sets the limit through `quotactl`. No program such as
`xfs_quota` is started. Then it writes an ack on the PV. The provisioner waits a short
time for the acks, but it does not block the binding on them.

## Size

The limit is the annotation on the PVC, applied by every agent within one interval. A
bad value never changes a limit. The limit is rounded down to 512-byte blocks. XFS
returns `ENOSPC` when a project is over its limit, and `statfs` inside the directory
shows the limit as the size of the file system, so `df` in the pod shows the quota.

## Readiness of a node

Each agent runs a preflight on its own node: the base path exists, it is on XFS, the
mount is the one expected, project quota is enforced, the block device is known, and a
probe works (a directory with a 1 MiB limit refuses 2 MiB). It sets the label to
`true` only when all pass and its first pass over the volumes had no error. When
something fails the label becomes `false`, so the scheduler stops placing new pods
there. Running pods are not evicted. A dead agent cannot clear its label: a stale
`true` is possible (open question 5 of the spec).

## Delete

When the PVC goes, the PV goes, and each agent notices a directory with its marker and
no PV. After `orphanTTL` (at least 10 minutes, so a reader can finish) it asks the API
server whether such a PV still exists, then removes the files without following
links, then removes the limit, and only if no other directory uses that project ID.

## What it does not do

It does not move data, replicate it, back it up, encrypt it, or isolate volumes from
each other beyond the directory mode. It does not resize through the Kubernetes
resize mechanism.
