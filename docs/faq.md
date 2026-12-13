# FAQ

**Does the data survive a node loss?** No. It is on one node's disk.

**Can a pod move to another node?** Yes, and it sees an empty directory. The old files stay on the old node.

**Can two pods share a volume?** Yes, on the same node, with `ReadWriteOnce` on a pinned class (`node-scratch`): both pods share the directory and the limit. With `ReadWriteOncePod`, and always on the floating class, no.

**Why is the size an annotation and not `requests.storage`?** Kubernetes cannot resize `local` volumes and rejects a smaller request. The annotation can go up and down.

**Is the quota hard?** Yes: the kernel returns `ENOSPC`. Existing files stay when the limit is lowered below the usage.

**Does it work on other file systems?** No. It needs XFS with project quota enforced.

**Does it work outside Talos?** The code does not need Talos; only the install page does. Only Talos was run.

**Why privileged?** The agent needs `mknod`, `quotactl` and `ioctl` on a host file system. Dropping to capabilities has not been run.

**What happens if the agent dies?** Quotas stay (they are in the kernel). New volumes on that node wait. The node label can stay `true` (open question).

**Why is `maxFileAge` off?** Removing files is dangerous. Set it only for logs that a pod left on an old node.

**What is the API group?** `xfsprovisioner.example` is a placeholder until the project has a domain.
