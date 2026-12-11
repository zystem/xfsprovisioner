# Testing

How-to, and the record of what was run. Results are JUnit XML in `results/`; the
exit code is the verdict and the XML is read as well.

## What exists

| Test | Command | Needs | Result file |
|---|---|---|---|
| Code checks (gofmt, `go vet`, staticcheck, govulncheck) | `tools/code_checks.py` | Go, a network the first time | `results/code_checks.xml` |
| Unit tests (race detector on) | `tools/unit_test.py` | Go, gcc | `results/unit.xml` |
| File system tests on real XFS | `tools/cluster_fs_test.py --context <ctx> --node <node>` | a cluster with an XFS volume with `prjquota` on the node | `results/internal_volume.xml`, `results/internal_preflight.xml` |
| End-to-end on a cluster | `tools/cluster_e2e.py --context <ctx> --workers <n1,n2,n3>` | the same on three nodes; takes about 13 minutes (the real 10 minute `orphanTTL`) | `results/cluster_e2e.xml` |
| Loop-device XFS tests | `tools/loop_xfs_test.py` | root, `mkfs.xfs`, `mount` | `results/loop_volume.xml` |
| All tests on a loop XFS with the race detector, and at least 80% statement coverage of `internal/` | `tools/loop_xfs_test.py --full` | the same, and gcc | `results/loop_full.xml`, `results/cover.out` |
| Docs tests | `tools/doc_test.py` | Go, Helm | `results/doc_tests.xml` |

The file system tests are never skipped by themselves: without `XFSP_TEST_BASE` they
fail. `XFSP_FS_TESTS=off` turns them into a printed "NOT RUN" notice, and
`tools/unit_test.py` prints that notice and says where they run.

Ports chosen by tests are below 32768. No test or check is switched off.

## What was run (2026-12-11)

On a Talos 1.14.2 test cluster with Kubernetes 1.37.1, three workers, the user volume
`logs` (XFS, `prjquota`, 8 GiB):

- File system tests: 19 volume tests and 4 preflight tests, 0 failed (worker 3).
- End-to-end: 17 cases, 0 failed. They cover node labels, PV and acks, `ENOSPC`, `df`
  showing the quota, the second pod `Pending`, raise and lower of the limit, a bad
  annotation, an empty directory on another node, PV removal, a refused access mode,
  the metrics and health endpoints, orphan removal after 10 minutes (and not before),
  and `maxFileAge` on an unused volume.
- The images build (31 MB each, `scratch`); the chart passes `helm lint`, `kubeconform`
  and a server-side dry run.

## What was not run

- The programs from the built images in a cluster (the end-to-end test runs the
  binaries from busybox pods). The images are not pushed anywhere.
- The chart installed in a cluster.
- The loop-device test and the CI workflows (written, not run: they need root and GitHub).
- An agent without `privileged`, a stale mount on a real cluster, `kubelet_volume_stats`,
  SELinux with a non-root app, a StatefulSet with `volumeClaimTemplates`, a Deployment
  with `Recreate`, an upgrade, and the alert drills.
- The nodes were the three workers of one cluster; nothing else.
