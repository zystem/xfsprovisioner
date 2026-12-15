# Use a volume in an app

How-to.

## The size

The size is the annotation `xfsprovisioner.example/size` on the PVC (a Kubernetes
quantity such as `500Mi` or `2Gi`). If it is missing the size is
`spec.resources.requests.storage`. After creation the request is not used any more:
Kubernetes cannot resize `local` volumes, so the annotation is the only knob.

Change the size with `kubectl annotate pvc <name> xfsprovisioner.example/size=1Gi --overwrite`.
Every agent applies it within one interval, with no pod restart, up or down. A value
that is not valid, or above `maxVolumeSize`, is refused: the limit stays and the PV
gets the Event `SizeRefused`. Lowering a limit below the usage keeps the files and
refuses new writes.

A write past the limit fails with `ENOSPC` (not `EDQUOT`). The app must rotate its files.

## Deployment

The access mode decides what a second pod on the same PVC does:

- `ReadWriteOncePod` (any class): the second pod stays `Pending`. A Deployment must use
  `strategy: Recreate`.
- `ReadWriteOnce` (only a class with `WaitForFirstConsumer`, so `node-scratch`): the
  volume is on one node, and all pods that use it run on that node and share the
  directory and its limit. A Deployment may use `RollingUpdate`. The floating class
  refuses it with an Event, because a floating volume has a different directory on
  every node.

## StatefulSet

`volumeClaimTemplates` work: each replica gets its own PVC and directory. The
annotation goes in the template's metadata.

```yaml
volumeClaimTemplates:
  - metadata:
      name: logs
      annotations:
        xfsprovisioner.example/size: 500Mi
    spec:
      accessModes: [ReadWriteOncePod]
      storageClassName: node-scratch
      resources: {requests: {storage: 1Gi}}
```

Not run: a StatefulSet and a Deployment in the cluster test (only bare pods were run).

## Move a volume to another node (experimental)

A pinned volume stays on its node. A planned move to another node is started by the owner of the
PVC with one annotation, and the owner scales the workload (the add-on never does):

```bash
kubectl annotate pvc <name> xfsprovisioner.example/move-to=<node>
kubectl get pvc <name> -o jsonpath='{.metadata.annotations.xfsprovisioner\.example/move-state}'
```

**Status: experimental, off by default.** It needs the provisioner with `--enable-move` (chart value
`provisioner.enableMove`) and the agents with the door (`agent.door.enabled`; the door needs an agent
image that has it, 0.2.0 has not). The flow, in short: the target agent makes an incoming directory;
the source agent copies the data while the pod runs (`movePasses` times); the state is then
`ready-to-stop` and you scale the workload to 0; after `moveQuiet` without a pod the source directory is
renamed to `<directory>.moved`, the last pass runs, and the PV is replaced by one on the target node
(`done`). The old directory stays for `rollbackTTL`. The caller waits for `done` and scales up. It is run
on a test cluster only (see [testing.md](testing.md)): do not use it on data you cannot lose.
The flow and the states are in [../SPEC.md](../SPEC.md) 5.5; the annotations are in
[reference/storageclass.md](reference/storageclass.md#annotations-and-labels).

Not run: a workload that uses the volume while it is replaced, a move back with the kept directory as
the base, `rollbackTTL` to its end, a restart of the provisioner in the middle of a move on the cluster
(unit tests only), a volume with millions of files.

## Where the data is

Two classes, two answers (see [storageclass.md](reference/storageclass.md)):

- `node-scratch` is **pinned**. The volume is made on the node where the scheduler puts
  the first pod and stays there. A pod that restarts, is evicted or is recreated by a
  StatefulSet goes back to the same node and sees its files. While that node is down,
  cordoned out of reach or not ready (label `xfsprovisioner.example/ready` is not
  `true`), the pod stays `Pending`: it is never started on another node with an empty
  directory. To give up the data, delete the PVC and its pod; the new PVC is made
  wherever the scheduler puts the pod. The data of the old one stays on the old node
  until `orphanTTL`.
- `node-scratch-any` is **floating**. Every ready node has a directory for the volume
  and a pod gets an empty one wherever it runs. Use it only for data that may start
  empty on every move, such as a cache.

Old files of an unused volume go when its PVC is deleted (after `orphanTTL`) or when
`maxFileAge` removes them.
