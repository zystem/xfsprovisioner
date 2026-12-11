# Production checklist

How-to. Tick each line; the ones marked "not run" have not been tried by the authors.

- [ ] The Talos volume is XFS with project quota enforced, on every node that has the agent. `agent --once` exits 0 there.
- [ ] `basePath` exists on every node and is inside `agent.hostPath`.
- [ ] The namespace has `pod-security.kubernetes.io/enforce=privileged`; nothing else runs in it.
- [ ] Images are pinned by digest (`image.tag`). Signing and an SBOM are not done yet.
- [ ] `maxVolumeSize` is set so that no single volume can take most of the disk; `xfsprovisioner_overcommit_ratio` is watched.
- [ ] `mode` is not `0777`. `uid` and `gid` match the apps (an open question).
- [ ] Alerts from [metrics](reference/metrics.md) are in place and were tried in a drill. Not run.
- [ ] Two provisioner replicas run, on different nodes.
- [ ] Drill: kill an agent pod; quotas must stay and the pod must come back. Not run.
- [ ] Drill: fill a volume; the app gets `ENOSPC`, other volumes are not affected. Run (see [testing](testing.md)).
- [ ] Drill: turn project quota off on one node; its label must become `false` within one interval. Not run on a real mount (the preflight code is tested; the label flip is covered by tests with a fake cluster).
- [ ] Apps use `strategy: Recreate` (Deployment) and one PVC per replica (StatefulSet).
- [ ] Backup: there is none. Do not put data here that you cannot lose.
- [ ] Upgrade: `helm upgrade`; volumes stay. Restart the agents after a StorageClass parameter change.
