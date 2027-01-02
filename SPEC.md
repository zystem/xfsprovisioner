# xfsprovisioner: node-local volumes with XFS project quotas

Status: draft 1, 2026-12-10. The project name `xfsprovisioner` was chosen by the owner
on 2026-12-11. The API group `xfsprovisioner.example` is still a placeholder and must
be chosen before the first release.

## 1. Summary

A small Kubernetes storage add-on for clusters on Talos Linux. It gives a pod a
directory on the local disk of the node where the pod runs. The directory has a size
limit (an XFS project quota). The pod may start on any node. Data is never moved
between nodes: a pod that moves finds an empty directory with the same quota.

It is made of two programs:

- **provisioner** (Deployment, 1 replica with leader election): turns a PVC into a PV.
- **agent** (DaemonSet): on every node, creates the directories, sets the quotas,
  cleans up, publishes metrics and tells the scheduler which nodes can be used.

There is no CSI driver, no helper pod and no disk formatting. Talos creates and mounts
the XFS file system. The agent only works inside it.

## 2. Problem

A common pattern: many apps write log files into one hostPath directory on the node,
and a DaemonSet (a log shipper) reads them. The problems of this pattern:

- there is no size limit: one noisy app can fill the disk of the node;
- rotated files are never removed unless someone writes a cleaner;
- all apps write flat into one directory, so a file name is the only identity;
- DirectPV gives quotas, but pins the pod to one node and deletes data with the
  volume; local-path-provisioner pins the pod too and has no quota.

Requirements from the owner:

1. The app writes to a local disk, and a DaemonSet can read the files.
2. The app is a Deployment (one replica) or a StatefulSet (2 to 3 replicas), and may
   start on any node.
3. If the app dies, the files stay at least 10 minutes so the reader can finish.
4. The size of the folder is limited.
5. Nodes where the quota cannot be applied are excluded.
6. Metrics are exported.
7. A second replica started by mistake must stay `Pending` forever.

## 3. Goals and non-goals

Goals: everything in section 2; one small image per component; no shell inside; works
on Talos; nothing is installed on nodes outside Kubernetes (except the Talos volume
setting in section 9).

Non-goals:

- replicating data, or keeping it when a node is lost (the volume is not highly available);
  a planned move of one volume by an operator is built behind a switch (section 5.5), experimental;
- real `ReadWriteMany`, snapshots, cloning, block volumes;
- formatting or mounting disks (DirectPV and LINSTOR do that);
- a CSI driver, or support for `volumeMode: Block`;
- quotas for data that was not created through this add-on (old flat files).

## 4. What was verified before writing this

All results below come from one throw-away test cluster and test objects only. They
are anonymised: no cluster, node, host or application names. Dates are absolute.

### 4.1 Run on 2026-12-10, on a test cluster (Kubernetes 1.36.1, Talos 1.14.2, 3 workers)

| Question | Result |
|---|---|
| `ReadWriteOncePod` on a `local` PV | Works. The second pod stays `Pending`: "PersistentVolumeClaim with ReadWriteOncePod access mode already in-use by another pod". After the first pod is deleted the second one starts. |
| `local` PV with `nodeAffinity` on a custom node label (not a hostname) | Works. Pods land only on labelled nodes. |
| kubelet creates a missing directory in `/var/mnt` | **No.** `hostPath: DirectoryOrCreate` fails with `mkdir ...: read-only file system`. A directory created by a privileged pod is mounted normally. |
| Pod starts before the directory exists (`local` PV) | First attempt fails with `path ... does not exist`; kubelet retries and succeeds about 3 s later. |
| Host file system under `/var` | XFS, mounted with `prjquota`. |
| `ioctl(FS_IOC_FSSETXATTR)` with a project ID and `FS_XFLAG_PROJINHERIT` from a privileged pod | Works. A sub-directory created later inherits the project ID. |
| `quotactl(Q_XSETQLIM)` and `Q_XGETQUOTA` for a project | Works. Limit 10 MiB: a 20 MiB write stops after 10 MiB with `ENOSPC` (errno 28, not `EDQUOT`). |
| Raising the limit with the file system in use | Works at once, no remount, no pod restart. |
| Lowering the limit below the usage | Accepted. Existing files stay readable; new writes fail with `ENOSPC`. |
| `statfs` on the quota directory | Reports the quota as the size (10, 30 and 5 MiB in the test). So `df` in the pod and kubelet volume metrics show the real limit. |
| `Q_XGETQUOTA` | Exact usage in O(1); no `du` needed. |

The test program (Python with `ctypes`) used these constants, which the agent must
reproduce: `FS_IOC_FSGETXATTR=0x801C581F`, `FS_IOC_FSSETXATTR=0x401C5820`,
`FS_XFLAG_PROJINHERIT=0x200`, `Q_XSETQLIM=0x5804`, `Q_XGETQUOTA=0x5803`,
`XQM_PRJQUOTA=2`, `FS_DQ_BSOFT=4`, `FS_DQ_BHARD=8`, `struct fsxattr` 28 bytes,
`struct fs_disk_quota` 112 bytes, block limits in 512-byte units.
`quotactl` needs the path of the block device node of the file system.

Test objects (namespace, 2 PVs, 1 StorageClass, node labels, host directories) were
created and then removed; nothing was left.

### 4.1a The test disk (read on 2026-12-11)

The test cluster has a Talos user volume named `logs` on each of the 3 workers, empty
when read: one 8 GiB disk (its own device, one partition), XFS, mounted at
`/var/mnt/logs` with `prjquota` (seen in `/proc/mounts`), about 7.8 GiB free. Only
reads were done on it. The tests of the agent run on this volume (see section 11,
items 3 and 4). The size is enough for limits of 100 MiB to 1 GiB, `ENOSPC` and
change-of-limit checks. The preflight refusal path is tested with a base path on a
file system without `prjquota` (the node system volume has it, so a loop device
mounted without `prjquota` is used there).

### 4.2 Not run (must be checked in the milestones)

- Enabling project quota on a Talos user volume: the exact setting name, whether it
  needs a remount or a new volume, and whether the data survives.
- Pods that start before a volume is mounted on the base path keep seeing the
  directory under the mount point. Expected from Linux mount semantics; not run on
  the test cluster.
- `kubelet_volume_stats_*` for a `local` PV (expected from `statfs`).
- The agent as a non-privileged container with capabilities only (`SYS_ADMIN`,
  `MKNOD`, `FOWNER`, `CHOWN`, `DAC_OVERRIDE`) instead of `privileged: true`.
- SELinux labels of new directories for non-root app containers (Talos is enforcing).
- `volumeClaimTemplates` annotations being copied into the PVCs of a StatefulSet
  (expected from the controller code).
- `persistentVolumeClaimRetentionPolicy` behaviour with this storage class.
- Many PVs times many nodes (hundreds of directories per node).
- The old expand controller: not needed, the design ignores `requests.storage` for the
  quota (section 6.3).

### 4.3 Spike for section 5.5: rsync as a Go library (2026-12-13)

Run on a workstation (not a cluster), with `github.com/gokrazy/rsync` v0.3.12 (BSD, needs
Go 1.27) between two directories over a loopback TCP connection. The tree had 883 MB in
21,093 entries: 20,000 small files, 20 files of 40 MB, a sparse file with a 100 MB hole,
hard links, symbolic links (one points out of the tree, one dangles), a FIFO, odd names,
modes including setuid, and an extended attribute. The reference was `rsync` 3.2.7 with
`-aHSX --numeric-ids`, which gives an identical tree.

| Question | Result |
|---|---|
| Does the API take our own stream? | Yes: `rsyncd.NewConnection(r, w, name)` with `Server.HandleDaemonConn` for the server, and `Cmd.DialContext` for the client. |
| Speed | First copy 4.5 s, a pass with no change 0.6 s. |
| Delta | 1 MiB appended and 64 KiB changed in files of 40 MB: 2.2 MB on the wire (the reference rsync: 1.6 MB). |
| Interrupted and run again | The tree became identical; no temporary files were left. |
| Symbolic links, FIFO, sparse file, odd names | Kept. |
| Hard links | **Lost.** `-H` is accepted and does nothing (`TODO: hard link check` in the library's receiver). |
| Extended attributes and ACLs | Not supported (rsync protocol 27). |
| Nanoseconds of mtime, the setuid bit | Lost. |
| `--numeric-ids`, `--inplace`, `--bwlimit`, `--modify-window` | Not supported. |
| A change of the same size within the same second of mtime | Missed by the default quick check; found with `--checksum` (2.9 s for 883 MB). |

Not run: ownership (the test ran as a normal user), memory with millions of files, the
library's own path confinement under attack, and a mix with the original rsync over the
network. The decision (2026-12-13) is to use the **original rsync, built static, in
inetd mode** (section 6.9), not the library: lost hard links and attributes without an
error are worse than an image with C code.

### 4.4 Spike for section 5.5: the static rsync in inetd mode (2026-12-14)

`rsync` 3.5.2 (protocol 33) was built static from the tarball of samba.org on Alpine 3.22:
`./configure --disable-openssl --disable-xxhash --disable-zstd --disable-lz4 --disable-idn
--disable-md2man`, `LDFLAGS=-static`, stripped: 923 KB, with ACLs and extended attributes
(the checksum is MD5 only). Its `.asc` signature was downloaded but **not checked**.

| Question | Result |
|---|---|
| Inetd mode | Works: `rsync --server --daemon --config=FILE .` on standard input and output, started by a program that stands in for the remote shell (`-e`); nothing listens. |
| Fidelity (in a container, as root) | A second pass shows no difference (`-n -i`). Kept: hard links, owner and group 1234:5678, setuid, extended attribute, ACL, nanosecond mtime, sparse file (50 MiB file, 4 KiB on disk), FIFO, symbolic links (also ones that point to `/etc` and `../../..`), odd names (`-dash`, a space and a newline). |
| Delta | A pass with no change sent 333 bytes. |
| Interrupted and run again | Killed after 2 s at 41 MB of 120 MB, run again with `--partial --inplace`: identical file. A killed client leaves the old daemon holding the module (`max connections = 1`) for a second or two: the next try gets `@ERROR: max connections (1) reached`, so the agent must retry and must kill the child when the connection ends. |
| Same size, same second | Missed by the quick check, found with `--checksum`. |
| Two nodes of the Talos test cluster (a TLS door, below) | 33 MB (a tree with a hard link, links to `/etc`, a FIFO, owner) from worker-1 to worker-2: the listings are identical, the hard link and the owner are kept, `/etc` of the target was not touched, a second pass sent 250 bytes. |

The door was a small Go program (not in the repository) with two modes: `serve` on the
target (TLS 1.3 with a certificate it makes at start, a bearer token on the first line,
`TokenReview` through the API server, then `rsync --daemon` on the connection) and `rsh`
on the source (pins the fingerprint, sends the token, copies standard input and output).
Things that went wrong and mean something for the design: the run **hung at the end**
while `exec.Cmd.Stdin` was a reader that is not a file (`Wait` waits for the copy; fixed
with `StdinPipe`), and a wrong fingerprint or a refused token ends with
`did not see server greeting` on the rsync side, so the door must log the reason itself.

Not run: millions of files (memory), a hostile client, the NetworkPolicy, the agent
doing this in place of the spike program, a quota on the target directory during the
copy, the signature check of the tarball, and anything on a node that is not Talos 1.14.

## 5. Architecture

```
 PVC (class node-scratch, RWOP)                    node label xfsprovisioner.example/ready
        |                                                   ^
        v                                                   | set / removed by agent
  provisioner --creates--> PV (local.path, nodeAffinity on label, annotations)
        |                        |
        | waits (best effort)    | watched by every agent
        v                        v
   ack annotations <------ agent on each node: mkdir + project ID + limit
                                 |
                                 +--> metrics, orphan cleanup, preflight
```

### 5.1 Flow: provision

1. A PVC with `storageClassName: node-scratch` appears. The provisioner checks it:
   access mode must be exactly `ReadWriteOncePod`; size must pass section 6.3;
   `volumeMode` must be `Filesystem`. Otherwise it emits an Event and does not create a PV.
2. It builds the directory name (section 6.2) and creates a PV:
   - `spec.local.path = <basePath>/<dirname>`;
   - `spec.nodeAffinity` requires the label `xfsprovisioner.example/ready=true`;
   - `spec.accessModes = [ReadWriteOncePod]`, `persistentVolumeReclaimPolicy: Delete`;
   - `spec.capacity.storage` = the PVC request (informational only);
   - annotation `xfsprovisioner.example/size` = the initial size in bytes.
3. Every agent sees the PV and creates the directory with the quota (section 6.4),
   then writes `ack.xfsprovisioner.example/<node>=<applied bytes>` on the PV.
4. The provisioner waits for acks from all nodes that are `ready=true`, at most
   `ackWait` (default 10 s), then returns the PV anyway. A late agent is covered by the
   kubelet retry (section 4.1). The wait only makes the quota exist before the first
   write in the common case. It is never an error. A metric shows the wait.

### 5.1a Decisions made while building M2 (2026-12-11)

- **Capacity of the PV is the PVC request**, not the limit. A PV smaller than the
  request is never bound by the PV controller (found by the cluster test). The limit
  is the annotation.
- **Initial size** is the PVC annotation; when the PVC has none, the storage request.
- **The ack wait does not gate binding.** The PV is bound to its claim at creation
  (`claimRef`), so a pod may be scheduled before the agents answer. The wait only
  produces the Event `AckMissing` naming the nodes that did not answer; the kubelet
  retry covers a late agent.
- **The agent never creates `basePath`.** It must exist (a missing one is the reason
  `base_missing`), so a missing mount is never hidden by a directory on the wrong disk.
- **A full volume is still reconciled.** Writing an extended attribute needs space, so
  the agent writes the owner marker, the owner and the mode only when they differ;
  otherwise a full volume could not be raised (found by the cluster test).
- **The agent reads the StorageClass once at start**, by name (`--storage-class`).
  Changing a parameter needs a restart of the agent.

### 5.1c Pinned volumes (decided 2026-12-13)

Until 0.1.0 every PV was floating: it could be used on any ready node and a pod got an
empty directory wherever it ran (the log tests of 2026-12-13 showed a pod that moved to
another node and found an empty volume). A PVC that looks like storage but forgets its
data on a move is a trap, so the default is now **pinned**, as with local-path and
DirectPV.

- The class `node-scratch` has `volumeBindingMode: WaitForFirstConsumer`. The
  scheduler sets `volume.kubernetes.io/selected-node` on the PVC. The provisioner
  does nothing before that (a PVC that cannot be served still gets its Event at once).
- It reads the Node. Not found, or label `ready` not `true`: Event `NodeNotReady` and
  the annotation is removed (PVC `patch`), so the scheduler chooses again.
- The PV gets the annotation `<group>/node = <node name>` and one more expression in
  the same node selector term: `kubernetes.io/hostname In [<the hostname label of the
  node>]` (the label, not the name: they can differ). `ready=true` stays, so a node
  whose preflight fails keeps its pods `Pending` instead of writing to a bad disk.
- The agent serves a PV with the annotation only when it names its own node; it makes
  no directory and writes no ack for the others. The provisioner waits for the ack of
  that node only.
- A PV without the annotation is floating, as before. PVs made by 0.1.0 therefore keep
  working. The class `node-scratch-any` (`Immediate`) makes floating PVs for caches.
- **Access modes.** A pinned PV accepts exactly one of `ReadWriteOnce` and
  `ReadWriteOncePod` (the PV offers the mode the claim asks for, or it is never
  bound). With `ReadWriteOnce` every pod of the claim runs on the pinned node and shares
  the directory and its limit; a Deployment can roll. A floating PV stays
  `ReadWriteOncePod` only: its directories differ per node, so `ReadWriteOnce` would be
  untrue. `ReadWriteMany` and several modes are refused.
- One agent serves both classes (`--storage-class=a,b`); their parameters must be equal.
- `volumeBindingMode` of a StorageClass is immutable. An upgrade from 0.1.0 deletes the
  old class first (CHANGELOG). Existing PVs and PVCs are not touched.
- A node that is lost takes its data and its pods stay `Pending`. This is the honest
  behaviour and not a fault; moving on means deleting the PVC.

### 5.1b Decisions made while building M3 (2026-12-11)

- **An orphan is a directory with our marker whose PV UID is in no PV.** The agent
  looks at all PVs, of any class and phase: a Released PV that is still there keeps its
  directory. The timer is in the memory of the agent: a restart starts it anew, so a
  directory lives longer, never shorter. Before the removal the agent asks the API
  server itself (not its cache) whether a PV with that UID exists.
- **Removal** (`Store.Remove`): marker must equal the PV UID, the project must be one
  of this agent; files go through `os.Root` (no links followed); the limit is set to 0
  after the files are gone, and only when no other directory uses the project ID. A
  failed removal keeps the limit and is reported as an error of the pass.
- **`maxFileAge`** has a minimum of 1 hour (a typo like `30s` must not empty a volume).
  Only volumes that no pod on the node used for at least 10 minutes are pruned. Files,
  links (as links) and then directories whose own modification time is older than the
  limit are removed; the volume directory stays. The agent needs `get, list, watch` on
  pods (an informer on its own node only).
- **The metric of stale usage** is `xfsprovisioner_volume_unused_seconds` [volume,
  namespace, pvc]: seconds since a pod on this node used the volume (since the agent
  first saw the volume, when it never saw a pod). It exists with and without `maxFileAge`.
- **Metrics not in the list of section 7:** `xfsprovisioner_orphans_removed_total`,
  `xfsprovisioner_files_pruned_total`, `xfsprovisioner_last_pass_timestamp_seconds`,
  `xfsprovisioner_is_leader`. `quota_errors_total` has the reasons `no_quota` and
  `enospc_probe`; `set_failed` is not counted separately (a failed set shows in
  `reconcile_errors_total`).
- **`/readyz` of the agent** is true while the loop ran in the last `3 * interval + 30s`
  (a pass stuck on a hung disk stops it). **`/readyz` of the provisioner** is true on a
  standby replica as well (a rollout must not wait for the lease);
  `xfsprovisioner_is_leader` tells which replica works.
- The volume series are made from the last pass at scrape time, so the series of a
  removed volume are gone at the next scrape.

### 5.2 Flow: change the size

The owner of the PVC edits the annotation `xfsprovisioner.example/size`. Each agent sees
the PVC change and calls `Q_XSETQLIM` (up or down) on its own node. No pod restart.
`spec.resources.requests.storage` is not used after provisioning. This avoids the
Kubernetes resize machinery, which does not support `local` volumes, forbids
shrinking, and reacts badly to size changes.

### 5.3 Flow: delete

PVC deleted, so PV deleted. `Delete()` in the provisioner only returns success. Each
agent finds a directory that has no PV and keeps it for `orphanTTL` (default 15 min,
never less than 10 min, so a reader can finish), then removes it and releases the
quota (section 6.5).

### 5.4 Flow: node health

The agent sets `xfsprovisioner.example/ready=true` on its node only when the preflight
(section 6.6) passes and the first full reconcile has finished. When the preflight
fails it removes the label (or sets `false`) at once. The scheduler then does not put
new pods with these volumes on that node. Running pods are not evicted.

### 5.5 Flow: move a volume to another node (built, off by default, experimental)

Status: a design from 2026-12-13, based on the spikes in 4.3 and 4.4. **Built and run
(2026-12-14, off unless the provisioner has `--enable-move`):** the part of the provisioner: steps
1, 4 (the switch, tried on the Talos test cluster), 5 (the provisioner's part), 6 (the end of the rollback
copy) and 7, and **the agent of the target node** (2026-12-14): the incoming directory with the limit and
the room check, the door with its policy, and the adoption of the directory when the PV has been replaced
(step 5), and **the agent of the source node** (2026-12-14): the rsync passes of steps 2 and 3
(`move-passes-done`), the quiet time (`move-source-idle`), the rename of the directory to `.moved`, the
last pass (`move-final-done`), and the way back of the directory when the move ends without a switch.
It runs behind the same switches, from the agent that has the door on (`--door-addr`): that agent can be
both the target and the source of a move. A full move with the real agents, the real rsync and a pod that
runs, is run by `tools/cluster_e2e.py` (see docs/testing.md). The contract is the PV annotations `move-target`, `move-incoming`, `move-passes-done`, `move-source-idle`,
`move-final-done` and `move-error`, described in
[docs/reference/storageclass.md](docs/reference/storageclass.md).

**Why.** A pinned volume (5.1c) stays on its node, and the volume is not highly
available. Sometimes a person or a balancer (such as `kubik`) wants to move a workload
to another node on purpose and keep its data on a fast local disk. This is a *planned*
move of one volume, started by the owner of the PVC. It is not replication: when a node
is lost before the move, its data is lost with it.

**Who does what.** The caller (a person, a script, `kubik`) sets one annotation and does
the scaling. `xfsprovisioner` never scales or deletes a workload and has no rights on
Deployments or StatefulSets. The provisioner holds the state and does the switch; the
agents of the two nodes move the bytes.

Annotations on the PVC:

| Annotation | Set by | Meaning |
|---|---|---|
| `xfsprovisioner.example/move-to` | caller | The target node. Removing it cancels a move that has not switched. |
| `xfsprovisioner.example/move-state` | provisioner | `copying`, `ready-to-stop`, `final-copy`, `switching`, `done` or `failed: <reason>`. |
| `xfsprovisioner.example/move-confirm` | caller | Drops the rollback copy at once (after `done`). |
| `xfsprovisioner.example/move-journal` | provisioner | The new PV as JSON, written before the old PV is replaced. |

On the PV: `xfsprovisioner.example/moved-from=<node>:<directory>:<old PV UID>`, and
`xfsprovisioner.example/move-source-idle` (written by the agent of the source node:
no pod of this node uses the PVC, with the time since when).

Steps:

1. **Accept.** Only a pinned PV can move. The target node must exist, be `ready=true`
   and differ from the source; it must have free space for the limit after
   `minFreePercent`; no other move of this PV may run. Otherwise `move-state` becomes
   `failed: <reason>`, the Event `MoveRefused` is written and nothing changes.
2. **`copying`.** The agent of the target node makes the directory with the same
   project limit and an *incoming* marker (`incoming:<old PV UID>`) and opens its door for
   this move (section 6.9). The agent of the source node then pushes the data with rsync,
   `movePasses` times (default 2), while the pod keeps running. The passes only make the last one short.
   Then `move-state` is `ready-to-stop` and the Event `MoveReadyToStop` is written.
3. **Stop and `final-copy`.** The caller scales the workload to 0. When the source agent
   has seen no pod use the PVC for `moveQuiet` (default 15 s) it writes
   `move-source-idle`, then **renames the directory to `<directory>.moved`**. A pod that
   starts on the old node after this finds no path and waits instead of writing to stale
   data. The source agent then does one more pass with `--checksum` (the quick check
   misses a same-size change in the same second, 4.3) and `--delete`. If a pod used the
   PVC again before the rename, the agent takes `move-source-idle` back and the move goes back to
   `ready-to-stop`. After the rename there is no way back for the move, but the directory comes
   back to its name when the move ends without a switch (cancel or failure: `move-target` is gone
   from the PV); while `move-target` is on the PV (also in `switching`) it stays renamed. If a
   directory `<directory>.moved` exists already (the rollback copy of an older move), the move fails
   before the rename with `move-error`.
4. **`switching`** (provisioner). The affinity of a PV cannot be changed and a PVC cannot
   be bound to another PV, so the PV is replaced by one of the same name:
   1. write the new PV to `move-journal`: the same name and `claimRef`, `nodeAffinity`
      with `kubernetes.io/hostname` of the target node and `ready=true`, the annotation
      `xfsprovisioner.example/node` set to the target, and `moved-from`;
   2. set `persistentVolumeReclaimPolicy: Retain` on the old PV, so that nothing removes
      data when it goes;
   3. delete the old PV and remove its finalizers; wait until it is gone. The delete
      alone does not finish: `kubernetes.io/pv-protection` keeps a `Bound` PV in
      `Terminating`, so the finalizer must be removed (run on a cluster, 2026-12-14);
   4. create the new PV from the journal. The PVC refers to the PV by name and the
      `claimRef` UID, so it is `Bound` again. It goes `Bound`, `Lost`, `Bound` within
      seconds (8 s in the run) and the PVC gets the Warning Event `ClaimLost` ("Data on
      the volume is lost!"), which is false here; no pod runs at that time. Alerts on
      `ClaimLost` or on a PVC in `Lost` must allow for it.

   Every step is idempotent and reads its state from the cluster: a new leader that finds
   a journal and no PV creates it, and one that finds the old PV with `Retain` goes on.
   No data is deleted at any step, so the only thing that is not undone is the metadata,
   and it can be rebuilt from the journal.
5. **`done`.** The target agent sees the PV with `moved-from`, writes the UID of the new
   PV into the marker of the incoming directory and writes its ack. The provisioner
   removes `move-to` and sets `move-state: done` and the Event `MoveDone`. The caller may
   scale up; the scheduler puts the pod on the target node.
6. **Rollback copy.** The directory `<directory>.moved` stays on the source node, with
   its limit, for `rollbackTTL` (a StorageClass parameter, default 24 h). The agent does
   not take it for an orphan while a PV has `moved-from` that names it. The caller can
   move the volume back with `move-to: <old node>`: the kept directory is the base, so
   only the difference travels. `move-confirm`, or the end of `rollbackTTL`, makes the
   provisioner remove `moved-from`; the directory then goes by the normal rule
   (`orphanTTL`, 6.5).
7. **Cancel.** Removing `move-to` before step 4 stops the move. The source stays as it
   was (the rename of step 3 is undone); the incoming directory goes after `orphanTTL`.
   After step 4 there is no cancel; use the move back of step 6.

New Events: `MoveStarted`, `MoveReadyToStop`, `MoveDone`, `MoveRefused`, `MoveFailed`.
New metrics: `xfsprovisioner_move_state{pvc,state}`, `xfsprovisioner_move_bytes_total`,
`xfsprovisioner_move_duration_seconds`, `xfsprovisioner_kept_volumes` and
`xfsprovisioner_kept_volume_age_seconds` (kept rollback copies take disk space; an alert
fires when one is older than `rollbackTTL`). New StorageClass parameters: `movePasses`,
`moveQuiet`, `rollbackTTL`, `moveBandwidth` (default: no limit).

## 6. Components

### 6.1 Language and layout

Go (decided by the owner on 2026-12-10). The Kubernetes client, the
external-provisioner library (`sig-storage-lib-external-provisioner`) and
`golang.org/x/sys/unix` (ioctl, `quotactl`) are all there. The two programs are separate binaries from
one repository, each in a distroless static image without a shell. No program starts
`xfs_quota`, `mkfs`, `rm`, `du` or a shell: everything is done by the language itself.
Helper scripts are written in ysh or Python, never in bash or `sh`.

### 6.2 Directory name and identity

`<namespace>_<pvcname>_<first 8 hex chars of the PV UID>`. It lets a reader tell the
replica from the path (for example `app_logs-app-1_3fa9c2d1`), and the UID part makes
a re-created PVC a new directory. At creation the agent sets the extended attribute
`user.xfsprovisioner.pv=<PV UID>` on the directory. Cleanup touches only directories that
carry this attribute.

### 6.3 Size rules

- Source of truth: annotation `xfsprovisioner.example/size` on the PVC (a Kubernetes
  quantity). If absent, the PV annotation value from provisioning is kept.
- `maxVolumeSize` (agent flag, default 50% of the file system): a bigger value is
  refused. The previous limit stays. The agent emits an Event and a metric.
- An invalid, zero or negative value is refused the same way.
- A limit below the current usage is accepted and counted in a metric
  (`xfsprovisioner_volume_over_limit`).
- ResourceQuota on `requests.storage` does not count the annotation. This is accepted:
  the disk is separate, and `maxVolumeSize` is the ceiling.

### 6.4 Agent: create and apply

For every PV of its class the agent, idempotently:

1. creates `<basePath>/<dirname>` with the `mode`, `uid`, `gid` from the class
   parameters (default `0770`, `0`, `0`; `0777` is allowed and marked dangerous);
   the directory inherits the SELinux context of its parent;
2. sets the project ID and `FS_XFLAG_PROJINHERIT` (only when different);
3. sets the block hard and soft limit with `Q_XSETQLIM` (only when different);
4. writes the ack annotation.

Project IDs: range `[2^30, 2^31)`. The kubelet uses its own range starting at 1048577
for emptyDir monitoring; the two ranges must never overlap. The agent keeps no
database: at start it reads the project ID of every directory under `basePath` and
rebuilds the table, then takes the lowest free number. Two directories with the same
ID are reported as `degraded` in a metric and never deleted.

The agent also needs the path of the block device of the file system (the `quotactl`
argument). It finds it from `/proc/self/mountinfo`. If the node does not exist in
`/dev`, it creates one in a private directory with `mknod`.

### 6.5 Agent: cleanup

- Directories with the marker attribute and no PV are removed after `orphanTTL`. The
  removal is done in Go (no `rm`), refuses to follow symlinks and never leaves
  `basePath`. Then the limit is set to 0 and the project ID is released.
- Optional class parameter `maxFileAge` (default: not set, meaning files are never
  removed). When set, files older than that are removed inside volumes that no pod on
  this node uses. This is for pods that moved and left logs on old nodes.
- A directory is "used on this node" when a pod on the node references its PVC.
  (v1 may ship without `maxFileAge` if the milestone is late; the metric of stale
  usage must exist in either case.)

### 6.6 Agent: preflight (decides `ready`)

All must pass, checked every 30 s (flag):

1. `basePath` exists and is on the expected file system: type XFS
   (`statfs` magic `0x58465342`); if `expectedMountpoint` is set, the device of
   `basePath` equals the device of that mount point in `/proc/self/mountinfo`
   (detects a pod whose view is stale because the volume was mounted after the pod
   started).
2. The mount has project quota enforcement (`prjquota` or `pquota`; `noquota` and
   `pqnoenforce` fail).
3. A probe: a temporary directory with a 1 MiB limit refuses a 2 MiB write with
   `ENOSPC`, then is removed. The probe project ID is reserved, and it is one for the file system, so the probe runs under an exclusive `flock` of `.xfsprovisioner-probe.lock` in the expected mount point (the base path when none is set); it waits up to 30 s for the probe of another agent.
4. Free space is at least `minFreePercent` (default 10%).
5. `Q_XGETQUOTA` and `Q_XSETQLIM` do not return `EPERM`/`ENOSYS`.

Each failure has its own reason in the metric `xfsprovisioner_node_ready_reason` and in a
node Event.

To see mounts that happen later than the agent, the agent mounts the parent directory
of `basePath` (not `basePath` itself) with `mountPropagation: HostToContainer`.

### 6.7 Provisioner

- Leader election (a Lease). One replica is enough; two are allowed.
- Watches PVCs of its class. No other cluster-wide work.
- Reads the node label and the ack annotations. For a pinned class it also reads the
  one node that the scheduler chose (5.1c).

### 6.9 Move transport (design, section 5.5; the door and the rsync in the image are built, the move is not)

- **Program.** The original `rsync`, built static from a pinned source tarball whose
  signature is checked, copied into the agent image next to the agent (the image stays
  `scratch`). The agent starts it with an argument list, never through a shell. The
  GPL-3.0 text and the offer of the source go into the image and the repository; the
  SBOM and the VEX document list it. Its version is pinned, and its CVEs are watched by
  the weekly workflow (open question 13 in section 13).
- **The data goes by push, into a chroot.** The agent of the **target** node starts
  `rsync --server --daemon` in inetd mode for each accepted connection (standard input
  and output are the connection) with a configuration it writes for this move: one module
  whose path is the incoming directory of this PV, `use chroot = yes`, `read only = no`,
  `write only = yes`, `numeric ids = yes`, `max connections = 1`, a timeout, and
  `refuse options` for what is not needed. Nothing listens except the agent's own TLS
  port. The agent of the **source** node runs the `rsync` client with
  `--rsh=<the agent binary in rsh mode>` and `<node>::<module>`; the agent binary opens
  the TLS connection and bridges its standard input and output. Pushing makes the
  receiver, which runs as root and writes content the tenant chose, the rsync daemon
  itself, and `use chroot` confines it to the incoming directory (open question 9).
- **Who may ask.** The TLS server certificate is made by the target agent at start and
  its fingerprint is published in an annotation of the Node, so the client pins it. The
  client sends a projected ServiceAccount token with the audience
  `xfsprovisioner-move`; the target agent asks the API server to review it
  (`tokenreviews`, `create`; the ClusterRole `system:auth-delegator` has it) and accepts
  it only for the ServiceAccount of the agent, when `authentication.kubernetes.io/node-name`
  in the answer is the node that the move leaves, for the PV that has `move-to` set to
  this node, and only in the states `copying` and `final-copy`. The agent writes the
  reason of every refusal to its log. The module has `filter = -x user.xfsprovisioner.*`: with
  `-X` the sender would otherwise copy the marker of its own directory over the marker of the
  incoming one (found on the cluster, 2026-12-14; the filter was checked in a container: the root
  marker stays, other extended attributes are copied). The answer to the sender is one word: `OK`,
  `REFUSED` or `BUSY` (a session is running on that directory; there is one for each
  incoming directory). Built in `internal/door` and run on two nodes of the Talos test
  cluster by `tools/door_e2e.py` (the policy there is a fixed one; the real policy is the
  state of the move, in `internal/agent/move.go`).
- **Rights.** The agent needs `CAP_SYS_CHROOT`, `CAP_CHOWN`, `CAP_FOWNER`, `CAP_DAC_OVERRIDE`
  and `CAP_MKNOD` for the daemon (the spike ran privileged; the smallest set is not
  worked out). It starts the daemon with an argument list and waits for it with
  `StdinPipe` (see 4.4), and kills it when the connection ends.
- **Options.** `-aHAXS --numeric-ids --delete --partial --inplace --stats` and the filter `-x user.xfsprovisioner.*`
  on the sender (the receiver has it in its module too), `--checksum` on the last pass and `--bwlimit`
  from `moveBandwidth` (in KiB/s, at least 1). Built by `door.Push` as an argument list, with the door's
  address, pin, token file and volume in the environment of rsync for `agent rsh`.
- **Runs of rsync.** One run at a time for a PV, in the background of the agent. A failed run waits
  `10 s` times the number of failures (at most 2 min) before the next. `BUSY` from the door is not a failure
  (a killed run holds the module for a moment); after 8 other failures in a row the agent writes
  `move-error` and the move fails. A run that ends after the move was cancelled or switched writes no
  signal (the PV is read again and the same move must still run).

### 6.8 StorageClass parameters

| Parameter | Default | Meaning |
|---|---|---|
| `basePath` | required | Directory on every node, inside the XFS with project quota. Must be the same on all nodes. |
| `mode`, `uid`, `gid` | `0770`, `0`, `0` | Directory permissions. `0777` is dangerous. |
| `maxVolumeSize` | 50% of the file system | Largest allowed size. |
| `orphanTTL` | `15m` (minimum `10m`) | How long a directory without a PV lives. |
| `maxFileAge` | unset (never delete) | See 6.5. |
| `ackWait` | `10s` | Best-effort wait for acks. |

`reclaimPolicy: Delete`, `allowVolumeExpansion: false`. `volumeBindingMode` is `WaitForFirstConsumer` for the
class `node-scratch` (pinned volumes, section 5.1c) and `Immediate` for `node-scratch-any` (floating volumes).
Changing a parameter needs a restart of the agent (stated in the reference page).

## 7. Metrics and health

Port 9090 on both programs; `/metrics`, `/healthz` (process alive), `/readyz`
(informers synced, for the agent also: not stuck in reconcile). Plain HTTP, or HTTPS (TLS 1.2 or later) when
`--metrics-tls-cert` and `--metrics-tls-key` are given; the certificate is read again when the files change.
No client certificate check and no login.

Agent (labels in brackets):

- `xfsprovisioner_volume_used_bytes`, `_limit_bytes`, `_used_inodes` [volume]
- `xfsprovisioner_volume_requested_limit_bytes`, `_applied_limit_bytes` [volume]
- `xfsprovisioner_volume_over_limit` [volume]
- `xfsprovisioner_orphan_dirs`, `xfsprovisioner_orphan_dir_age_seconds`
- `xfsprovisioner_node_ready`, `xfsprovisioner_node_ready_reason` [reason]
- `xfsprovisioner_fs_size_bytes`, `_fs_free_bytes`, `xfsprovisioner_overcommit_ratio`
- `xfsprovisioner_quota_errors_total` [reason: no_quota, set_failed, enospc_probe]
- `xfsprovisioner_reconcile_duration_seconds`, `_reconcile_errors_total`

Provisioner: `xfsprovisioner_provision_total` [result], `_ack_wait_seconds`,
`_ack_missing_nodes`.

Volume series disappear when the volume is removed (no stale cardinality). Alert
examples go in the docs: usage over 80% of the limit, `node_ready == 0`, overcommit
over 1, requested differs from applied for over 5 minutes, orphans past TTL.

## 8. Security

- The agent needs rights to the host file system and to `quotactl`: start with
  `privileged: true`, then try to drop to capabilities (4.2). Its namespace is labelled
  `pod-security.kubernetes.io/enforce: privileged`. The provisioner runs as
  non-root with the `restricted` profile.
- RBAC, agent: `get,list,watch` on PersistentVolumes, PersistentVolumeClaims, Pods (its own node's, for unused volumes);
  `patch` on PersistentVolumes (annotations only) and Nodes (labels only); `create` on
  Events. Provisioner: PVs full, PVCs `get,list,watch,patch` (it removes the scheduler's
  node choice, 5.1c), Nodes `get,list`, StorageClasses `get,list,watch`, Leases, Events.
  The move (5.5) adds `create` on `tokenreviews` for the agent, and `patch` on its own
  Node's annotations.
- Directory permissions are the only isolation between volumes on a node; the doc says
  so. Workloads may use `hostPath` anyway, so this is no weaker than today.
- Images: signed, SBOM, no shell, no package manager.

## 9. Talos requirements

- The base path is inside a Talos user volume (XFS, mounted at `/var/mnt/<name>`).
- Project quota must be on for that volume. Check the setting name and effect in the
  Talos documentation of the installed version; do not assume it applies without a
  remount.
- kubelet cannot create directories under `/var/mnt` (section 4.1), so only the agent
  creates them. `local` PVs need the path to exist; the retry covers the short gap.
- An existing user volume can be reused. The agent writes only in `basePath`
  (for example `/var/mnt/<name>/scratch`). Files that were not created through this
  add-on are untouched and have no quota.
- A volume that is mounted after pods started leaves those pods on a stale view (they
  keep the directory under the mount point). After any change to the volume, restart
  all pods that use it, in one pass. The agent's `expectedMountpoint` check makes
  this visible.

## 10. Failure behaviour

| Event | Result |
|---|---|
| Agent down on a node | Existing directories keep their quota (kernel). New PVs have no directory there until it returns; the pod waits in `ContainerCreating`. The label may go stale: `ready` is not removed by a dead agent. A controller-side expiry of `ready` is an open question (section 13). |
| Quota fails on a node | `ready` removed within one preflight interval. Nothing is evicted. |
| Quota exceeded by an app | Writes get `ENOSPC`; reading is not affected. The app must rotate. |
| Pod is recreated or moves | A pinned volume (the default class): the pod goes back to the node of its volume, or stays `Pending` while that node is down or not `ready`; it never gets an empty directory elsewhere. A floating volume (`node-scratch-any`): an empty directory on the new node, old files stay on the old node. |
| Second pod uses the same PVC | `Pending` with `ReadWriteOncePod`: a Deployment needs `strategy: Recreate`, a StatefulSet does not. With `ReadWriteOnce` on a pinned volume the pods share it on its node. |
| Node lost | Its pinned volumes are lost with it; their pods stay `Pending`. To go on, delete the PVC and the pod: the new PVC is made on the node the scheduler chooses, and it is empty. |
| A move fails (5.5) | Before step 4 of 5.5 the source is unchanged; the incoming directory goes after `orphanTTL`. After it, the data is on the target and the old copy is kept for `rollbackTTL`. |
| PVC deleted | Directory removed after `orphanTTL` on every node. |
| Provisioner down | Existing volumes work. New PVCs wait. |
| File system full | The probe and `minFreePercent` flip `ready`; usage metrics alert. |
| Same project ID on two directories | `degraded`, no deletion, alert. |
| API unreachable | Agent keeps working with its last state; the label is not changed. |

## 11. Test plan

The owner's rules apply: no test is switched off; every skipped check says what did
not run and where it runs; results are JUnit XML (Go: `gotestsum --junitfile`), and
the result file is checked as well as the exit code; test ports are below 32768.

1. **Unit:** size parsing; directory names; project ID allocation and recovery;
   struct layout of `fsxattr` and `fs_disk_quota` (sizes 28 and 112); annotation
   handling; GC decisions.
2. **File system integration (needs root and a loop device with
   `mkfs.xfs` + `mount -o prjquota`):** `ENOSPC` at the limit; raise and lower; usage
   numbers; `PROJINHERIT` in sub-directories; two volumes do not affect each other;
   orphan removal; refusal to leave `basePath` and to follow symlinks. If the CI
   runner cannot mount, the job says so and names the machine where it runs.
3. **Cluster (kind or the Talos test cluster; on the Talos test cluster the base path
   is the `logs` user volume of section 4.1a):** the checks of section 4.1 as automated
   tests; second pod `Pending` with RWOP; Deployment with `Recreate`; StatefulSet with
   3 replicas and `volumeClaimTemplates` (annotation copied, one directory per
   replica); node label flips on `noquota`; new node joins and gets directories for
   existing PVs; agent restart is a no-op; provisioner leader change.
4. **Talos test (one real node, the `logs` user volume of section 4.1a):** quota on the user volume; `statfs` size equals the
   limit; SELinux: a non-root container can write into a new directory.
5. **Docs tests:** every flag, class parameter, metric and Event reason has a line in
   its page; the README try-it commands are run and the output compared.

## 12. Deliverables and project rules

- Repository with the two programs, a Helm chart, container build files (one program
  per step, logic in scripts in Python or the project language, never a shell), CI.
- Documents (English, short sentences), following the owner's documentation rules:
  README in the order: what it is; when to use and when not; picture; one-minute
  try-it with printed output; install table; glossary; links grouped by reader goal.
  Pages of one kind each (tutorial, how-to, reference, explanation) with an index;
  a troubleshooting page by message; an FAQ; a production checklist (Talos volume,
  quota check, label meaning, metrics, alerts, upgrade, drill: kill an agent, fill a
  volume); supported versions; changelog. Defaults and "needs restart" are written for
  every setting. A claim that was not run is written "not run".
- A macOS check is not needed. The project is added to the OpenSSF Best Practices
  site and brought to Silver with all three baseline levels filled.
- Branch rules: work on a branch, delete it after merge. Commit, push and pull request
  only with the owner's explicit yes.

## 13. Open questions

1. API group (placeholder above). The project name is decided: `xfsprovisioner`.
2. Language: decided on 2026-12-10, Go. (Kept in the list so the numbering stays.)
3. Does the Talos setting for project quota apply live, and does it keep the data?
4. What UID and group do the apps run as? It decides the default `mode`, `uid`, `gid`
   and whether `fsGroup`-like handling is needed.
5. Should `ready` expire by itself if an agent dies (a heartbeat annotation plus a
   controller in the provisioner)? Without it, a dead agent leaves a stale `true`.
6. Is `maxFileAge` needed in v1?
7. New layout for the readers: a log shipper that reads one flat directory must read
   a per-volume layout (`<basePath>/*/*.json`). Who changes the shipper configs, and
   in what order?
8. Default quota size per app, and the node reserve (`minFreePercent`).
9. (Answered in design, 2026-12-14.) The receiver is the rsync daemon with `use chroot`
   (6.9), pushed to by the source agent; links to `/etc` and `../../..` were copied as
   links and nothing outside the module changed (4.4). Not run: a hostile client, links
   replaced during a pass, device nodes, and the smallest set of capabilities.
10. (Answered, 2026-12-14.) A PVC is `Bound` again after its PV is deleted and made
    again with the same name and `claimRef` (step 4 of 5.5), after a short `Lost` and a
    `ClaimLost` Event. Run on the Talos test cluster with a static PV (hostPath, class
    without a provisioner), the PV moved from one worker to another, a new pod started on
    the second and wrote a file. Not run: a pod that was running during the replacement,
    the same with a PV made by this provisioner, a Kubernetes version other than the
    test cluster's.
11. (Answered, 2026-12-14.) Yes. On Kubernetes 1.37.1 the token has the claim
    `kubernetes.io.node.name`, and `TokenReview` returns it as
    `authentication.kubernetes.io/node-name` (also the node UID and the pod name and UID);
    a wrong audience is refused. Not run: other Kubernetes versions (the claim is tied to
    the node binding of ServiceAccount tokens, which older versions may lack).
12. (Partly answered, 2026-12-14.) `hostPort` works: a pod on worker-1 reached a pod on
    worker-2 through the node address and port 8443, and also through the pod address.
    Not run: `hostNetwork`, which port the add-on takes, and what NetworkPolicy fits.
13. Pin and watch the `rsync` version (its CVEs are not seen by `govulncheck`); what the
    weekly workflow checks, and how the GPL obligations are met in the images. Known
    from 4.4: 3.5.2 builds static on Alpine 3.22 in 923 KB. Open: the signature check of
    the tarball, where the build lives (a Dockerfile stage with a pinned digest), and the
    reproducibility of that build.

## 14. Rollout

1. Test cluster: enable project quota on one node, run the agent only, run all tests
   of section 11.
2. Pilot with one non-critical app (`strategy: Recreate`, one PVC, the log shipper
   reading both layouts for a while).
3. Roll out environment by environment, one app at a time; old flat files stay until
   the app moves.
4. Rollback of one app: put the `hostPath` volume back; the data in the quota
   directory stays until `orphanTTL` after the PVC is deleted.

## 15. Milestones (rough, one developer; estimates, not measured)

| Milestone | Content | Estimate |
|---|---|---|
| M1 | Agent core: directories, project ID, limits, preflight, label, tests on loop XFS | 4 to 5 days |
| M2 | Provisioner, acks, StorageClass parameters, cluster tests | 3 to 4 days |
| M3 | Metrics, health, cleanup, `maxFileAge` | 2 to 3 days |
| M4 | Helm chart, docs and doc tests, JUnit output, CI | 4 to 5 days (built 2026-12-11; chart not installed in a cluster, CI not run, see docs/testing.md) |
| M5 | Talos test, pilot on a test cluster, fixes | 3 to 5 days |

## 16. Acceptance

- A Deployment with one replica and a StatefulSet with three replicas write logs to a
  PVC of the class on any node; the DaemonSet reader sees them.
- A write past the limit fails with `ENOSPC`; changing the annotation changes the
  limit within 10 seconds on every ready node, with no pod restart.
- A second pod on the same PVC stays `Pending`.
- A node without project quota is not used by new pods within one preflight interval.
- A deleted PVC leaves its directory for at least 10 minutes on every node.
- All metrics of section 7 exist; the alerts of the docs fire in a drill.
- The tests of section 11 pass, each with a JUnit result file.
