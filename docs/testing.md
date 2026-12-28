# Testing

How-to, and the record of what was run. Results are JUnit XML in `results/`; the
exit code is the verdict and the XML is read as well.

## What exists

| Test | Command | Needs | Result file |
|---|---|---|---|
| Code checks (gofmt, `go vet`, staticcheck, govulncheck, golangci-lint) | `tools/code_checks.py` | Go, a network the first time | `results/code_checks.xml` |
| Unit tests (race detector on) | `tools/unit_test.py` | Go, gcc | `results/unit.xml` |
| File system tests on real XFS | `tools/cluster_fs_test.py --context <ctx> --node <node>` | a cluster with an XFS volume with `prjquota` on the node | `results/internal_volume.xml`, `results/internal_preflight.xml` |
| End-to-end on a cluster | `tools/cluster_e2e.py --context <ctx> --workers <n1,n2,n3>` | the same on three nodes; takes about 25 minutes (the real 10 minute `orphanTTL`). `--only-pinned` runs only the pinned-volume cases (with the move cases about 12 minutes); `--only-restart` only the cases that kill an agent in the middle of a move, about 8 minutes | `results/cluster_e2e.xml`; a failed kill case adds the free space and the directory sizes of each node, the node conditions (`DiskPressure`), the pods that are being deleted and the events of the namespace |
| Fuzz targets of the parsers (Go native fuzzing) | `python3 -I tools/fuzz.py --seconds N --corpus DIR --crashes DIR --cache DIR --junit FILE` (the same in every repository; `--seconds 180` is a pull request, `10800` the weekly run on CiNim) | Go | `results/fuzz.xml`, and the inputs that fail in `internal/*/testdata/fuzz/` |
| Soak test with chaos on a cluster (hours) | `tools/cluster_soak.py --context <ctx> --workers <n1,n2,n3> --hours 8` | the same as the e2e; **runs for hours: start it from Buildbot or GitHub, not from a laptop that can sleep** (see below). `--hours 0.1` is a try (the end checks add up to 25 minutes) | `results/cluster_soak.xml`, `results/soak-events.jsonl`, `results/soak-samples.csv`, `results/findings/` |
| Log tests on node-scratch volumes | `python3 tests/logtest/logtest.py setup`, then `run [name ...]`, then `teardown` | the cluster `admin@home` with fluent-bit and a test VictoriaLogs in the namespace `xfs-logtest` (made by the helmfile of the cluster, not by this repository); **not run in CI, because it needs that cluster** | `results/logtest.xml` (JUnit); the exit code is the verdict |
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

## What was run for pinned volumes (2026-12-13)

On the cluster of 2026-12-11 (Kubernetes 1.37.1, three workers), with the binaries of the
branch run from busybox pods, as above. `tools/cluster_e2e.py` in full: 24 cases (the 16 floating ones of 2026-12-11 still pass, plus 8 pinned), 0 failed. The pinned cases:
They cover: no PV before a pod is scheduled; the PV names the chosen node (annotation
and `kubernetes.io/hostname`) and keeps `ready=true`; only that agent makes the
directory and writes an ack, on the other two nodes there is no directory; the quota
(`ENOSPC`, `df` shows 8 MiB); a recreated pod lands on the same node and reads its file;
a pod forced to another node stays `Pending` ("didn't match PersistentVolume's node
affinity"); a chosen node that does not exist gives `NodeNotReady` and the scheduler's
annotation is removed; deleting the PVC removes the PV.

## What was run for the release 0.2.0 (2026-12-14)

The released images and chart (`0.2.0`, pulled from ghcr) were installed over 0.1.0 on the same cluster
(`kubectl delete storageclass node-scratch`, then `helmfile apply`): five pods running, the classes
`node-scratch` (`WaitForFirstConsumer`) and `node-scratch-any`, `ready=true` on the three workers. One
PVC of `node-scratch` with a pod: the PV was made on the node of the pod, `df` showed 8192 KB, a write
past it gave `ENOSPC`. The cluster case that makes the PV again on another node (a step of the design
of [../SPEC.md](../SPEC.md) 5.5, not a feature) was added to `tools/cluster_e2e.py`: `--only-pinned`
10 of 10 (the binaries of the branch). Not run on the released images: the full end-to-end test, and
an upgrade with volumes of 0.1.0 in use.

**2026-12-17, the release 0.2.1** was installed over 0.2.0 in the same cluster with `helm upgrade` from the published chart
(the values of the installed release; see [verifying-releases.md](verifying-releases.md) for the digests): five pods running
and `ready=true` on the three workers; the classes were not made again. One PVC of `node-scratch` with a pod (8 MiB):
a write of 4 MiB passed, the next one of 12 MiB gave `No space left on device`. Not run on 0.2.1: the full end-to-end test
and an upgrade with volumes in use.

## What was run for the agent of the target node (2026-12-14)

Unit tests (`internal/agent/move_test.go`): the incoming directory is made (marker `incoming:<old UID>`,
the limit of the volume, no ack) for the states `copying`, `ready-to-stop` and `final-copy` and for no other
state or target; not enough room and a directory of another PV write `move-error` once and make nothing; the
directory is not an orphan while the move runs and becomes one, with a whole `orphanTTL`, after a cancel; a
stale cache cannot remove it; the new PV adopts the directory (marker, ack); the policy of the door allows one
sender (the ServiceAccount of the agents, the node of the volume, an incoming directory that is ready) and
refuses eight other cases. `internal/door`: the volume name reaches the policy; `Publish` and `Lookup` of the
fingerprint and the port on the Node. `tools/cluster_fs_test.py` on a real XFS (the adoption of a directory
and the marker helpers): 21 tests, 0 failed. `tools/cluster_e2e.py --only-pinned` on the Talos test cluster
(the agents run with the door, the rsync of the image and a token for the source): 16 cases, 0 failed. In the
case of the full move the target agent makes the incoming directory and the Node has the fingerprint; the
test, in the place of the agent of the source node, pushes the volume through the door with the real
`agent rsh` and rsync (a first pass, then a `--checksum` pass that sends nothing); after the switch the target
agent adopts the directory and acks, and a pod on the target node reads the file, sees the hard link and the
whole 3 MB file. **Found by that test:** with `-X` the sender copied the marker of its own directory over the
incoming one, so the adoption failed and the move failed; the module now has `filter = -x user.xfsprovisioner.*`
(checked in a container as well). **Also found, by a flaky unit test run 60 times (it failed in 2 of 30):** two workers could accept the same
move twice (the second with a PVC from a cache that was behind) and the second accept cleared the signals
that an agent had written meanwhile, `move-incoming` among them. That most likely explains one run of the
cluster case in which the door answered `REFUSED` to the first push (the log was not kept then; the test
now prints the log of the target agent when a push fails). Accepting again now only brings the PVC up to the
PV and keeps the signals (`TestAcceptingAgainDoesNotClearTheSignals`). Not run: a hostile sender, millions of files, a restart of the target agent in the middle of a move.

**The chart with the door on** (`tools/chart_cluster_check.py`, 2026-12-14, Talos test cluster, 3 cases, 0 failed):
the arguments of the agent name the ServiceAccount of the chart (`<namespace>/<name>-agent`) and the port, and
are absent with the door off; the API server accepts every object (server-side dry run: `hostPort`,
volumes, RBAC); after the RBAC objects are really applied, the ServiceAccount of the agents may create
`tokenreviews` and patch nodes with the door on and may not create `tokenreviews` with it off (the check was
shown to fail when the rule is always on). **Not run:** the chart installed with images that have the door
(none is published: the released 0.2.0 images do not know `--door-addr`), so the DaemonSet with the door was
never started from the chart; the e2e runs the same binaries from pods.

## What was run for the move, provisioner half (2026-12-14)

Unit tests (`internal/provisioner/move_test.go`, under the race detector): the move is off unless
enabled; a move is accepted or refused with a reason (a floating volume, a PV of another claim or not
made by the add-on, not Bound, the node it is on, a missing node, a node that is not ready) and a failed
move is sticky until `move-to` goes; the states follow the signals (passes, idle source, final copy; a pod
that comes back undoes `final-copy`); the new PV has the same name, the claim by UID, the target host
in the affinity, no acks or signals, `moved-from` and `moved-at`, and the reclaim policy of the old one;
the old PV is `Retain` when it is deleted; the switch is finished after a stop at every one of its steps;
cancel leaves no trace and does nothing once the switch began; a new target restarts the move; an agent
error fails it; `move-confirm` and `rollbackTTL` end the rollback copy; a move back after `done` is another
move; and `Run` drives a move from PVC and PV events. `tools/cluster_e2e.py --only-pinned` on the Talos test
cluster: 16 cases, 0 failed, among them 6 new `move:` cases: refused (and sticky, and cleared), cancelled, a full
move with the real agents (see below), and `move-confirm`. Not run: a workload
that uses the volume while the PV is replaced, a provisioner that stops in the middle of the switch on the
cluster (only in unit tests), the chart value `provisioner.enableMove` in a cluster.

## What was run for the door (2026-12-14)

`internal/door` has unit tests (under the race detector): the connection is bridged to a child
process, the five refusals (a token that the API server refuses, a policy that refuses, a relative
path, a path with a newline, the root, an unclean path, a wrong fingerprint), one session for each
directory (`BUSY`), a child that ignores the end of its input is killed after a grace time, a limit on
a session, the configuration file is removed, and `KubeReviewer` against a fake API server (not
authenticated, other audience, no node name, two node names). `tools/door_e2e.py` on the Talos test
cluster, two workers, 6 cases, 0 failed: the real `agent rsh`, the static rsync taken from the image,
and `tools/doorcheck` as the door; a tree with a hard link, an owner, links out of the tree, a FIFO and a
sparse file arrives intact (listings equal, hard link kept, `/etc` of the target untouched); a second
pass sends nothing; a sender on the wrong node and a wrong fingerprint are refused (the door logs why);
a sender killed in the middle does not block the next session. The image builds (45.3 MB, rsync 3.5.2
runs in it). Not run: the door started by the agent (it is not wired yet), a hostile sender, millions of
files, `hostPort`/`NetworkPolicy` in the chart, the smallest set of capabilities (the pods ran
privileged), a build of the image on another machine to compare the rsync bytes.

## What was run for the rollback-copy guard (2026-12-14)

Unit tests (`tools/unit_test.py`: 87 tests, 0 failed, 14 skipped as above) cover: a directory
named by `moved-from` of a PV for this node is kept for any time and counted as kept, not as an
orphan; it becomes an orphan only after the annotation goes, and then waits a whole `orphanTTL`;
`moved-from` of another node, a value that is not three parts and a PV that is not of the add-on
keep nothing; a cache that is behind cannot remove it (the API server is asked). The cluster case
that makes a PV again on another node (`--only-pinned`, 10 of 10, the binaries of the branch)
also checks that the old node counts one kept volume, its orphan count does not grow and the
directory stays. Not run: waiting for `orphanTTL` on the cluster (the minimum is 10 minutes), and a
move that makes `moved-from` itself (a move does make it now, see the move cases of `cluster_e2e.py`; its end by `rollbackTTL` is not run).

## What was run for Go 1.27.5 (2026-12-13)

`go.mod` and both Dockerfiles moved from Go 1.26.12 to 1.27.5 (it contains the fix of
GO-2026-7038). On that Go: `tools/code_checks.py` 4 of 4 (govulncheck reports nothing;
staticcheck had to move from 2026.1 to 2026.2.2, because 2026.1 cannot read the export
data of Go 1.27, and the tools are now built with the Go of `go.mod`),
`tools/unit_test.py` 81 tests 0 failed (14 skipped: the file system tests, see above),
`tools/doc_test.py` 10 of 10, `tools/repro_check.py` both programs identical in two
builds, and both images built with `golang:1.27.5` (44.3 MB and 44.1 MB; the 31 MB of
2026-12-11 is out of date: the same code gives 43.9 MB with Go 1.26.12). The agent
image starts and runs its preflight. Not run on this Go: the cluster end-to-end test and
the CI workflows.

## What was not run

- Pinned volumes with the images and the chart installed in a cluster, a node that is
  down while its pod waits, a node whose preflight fails after a pod was chosen, and an
  upgrade from 0.1.0 (delete the class, `helm upgrade`).


- The programs from the built images in a cluster (the end-to-end test runs the
  binaries from busybox pods). The images are not pushed anywhere.
- The chart installed in a cluster.
- The loop-device test and the CI workflows (written, not run: they need root and GitHub).
- An agent without `privileged`, a stale mount on a real cluster, `kubelet_volume_stats`,
  SELinux with a non-root app, a StatefulSet with `volumeClaimTemplates`, a Deployment
  with `Recreate`, an upgrade, and the alert drills.
- The nodes were the three workers of one cluster; nothing else.

## The move with the real agents (2026-12-14)

`tools/cluster_e2e.py --only-pinned` on the Talos test cluster, 3 workers, the binaries of the branch and
the rsync of the image: **16 cases, 0 failed.** The test does only what the caller does: it sets `move-to`
on a PVC whose pod runs and, when the state is `ready-to-stop`, writes into the volume and deletes the
pod. The agents do the rest: two passes through the door while the pod runs (the first sent 3,000,005
bytes, the next ones 0), the quiet time, the rename of the directory to `<directory>.moved`, the last
pass (`--checksum`, 18 bytes: the data written after the passes), and the switch. After `done` a pod on the
target node reads the file and the line written after the passes, sees the hard link and the whole 3 MB
file; the old node has `<directory>.moved` with the data and no empty directory of the old name, and
counts one kept volume more. A cancel in `ready-to-stop` leaves no signal on the PV. `move-confirm` ends
the rollback copy. `tools/cluster_fs_test.py` on a real XFS: 22 tests of the volume store (with the new
rename: marker, project and limit stay, nothing is replaced, no name leaves the base), 4 of the preflight,
0 failed. Unit tests of the source agent (`internal/agent/source_test.go`, `-race`, 30 runs): passes and their
number, no data before the target says it is ready, no stale signal after a cancel, the quiet time and its
restart when a pod comes back, the rename and the last pass, the way back when a pod returns before the
rename and when the move ends after it, a rollback copy in the way, retries and the number of failures,
`BUSY`. `internal/door` (`push_test.go`): the arguments and the environment of rsync, what it refuses.

**Found by the cluster test:** the agent put the renamed directory back while the state was `switching`
(it took "not moving away" for "the move ended"), so the PV was replaced and the data was in the wrong
place; the directory now goes back only when the PV has no `move-target` (`TestSourceKeepsTheRenamedDirectoryWhileTheProvisionerSwitches`,
which fails on the old code). **Test setup:** the agents that are installed in the same cluster
(`xfsprovisioner` 0.2.0) share the XFS, the node label and the number of the quota project that the probe
uses with the agents of the test, and made both fail their probes at random (`no space left on device`,
`gave <nil>, wanted ENOSPC`) and flip the label, so some runs failed before the move began. They were
scaled to 0 (a node selector that matches no node, then removed) during the last run, with the user's yes.
**Not run:** the bandwidth limit (`moveBandwidth`), `rollbackTTL` to its end after a real move, a move
back with the kept directory as the base, a hostile
sender, a volume with millions of files, the chart with an image that has the door (none is published),
`maxFileAge` on a volume that is moving.

## An agent killed in the middle of a move (2026-12-15)

`tools/cluster_e2e.py --only-restart` on the Talos test cluster, 3 workers (with the installed agents paused, see
above): **4 cases, 0 failed** in the last run. Each case moves a volume with 300 MB of random bytes
(`sha256sum` written by the pod), kills one agent with everything it started (`kill -9` of the pids
that `pidof agent` and `pidof rsync` give, which is what a container restart does), starts it again with
the same arguments, and expects the same end as without a kill: `done`, the PVC `Bound`, the PV on the
target node, the checksum `OK` and the whole size on the target node, a `.moved` rollback copy on the old node. The
cases, and what the logs say about where the kill fell (the test prints it; the window is a race):

| Killed | When | What the logs show |
|---|---|---|
| target agent | a pass is being received | the run of the source failed (1) and was run again; none had finished |
| source agent | it sends the first pass | nothing finished before; the new agent ran the passes and the last pass again (the old agent cannot log its own death) |
| source agent | after the rename, before the last pass | both passes had finished, the last had not; the new agent found `<dir>.moved` and sent the last pass (1) |
| target agent | the last pass begins | the last pass of the source failed once and ran again; the move ended |

What this shows: the state of a move is in the annotations and in the names of the directories, so a restarted
agent goes on from there. The target agent makes a new certificate and publishes a new fingerprint at start,
and the source reads it at each run, so a run after the restart pins the new one. **Not shown:** that the kill
fell in the same place every time (the first case and the third have evidence in the logs, the second
only by how it is triggered); a kill of both agents in one move; a kill during the switch (the provisioner
does that part, and its restart is in unit tests only). **One failure not explained:** in one of three runs of
the case "target agent killed while a pass is received" the second pod did not become `Running` within 150 s
after `done` (the PV was on the target node, the PVC `Bound`); the next run passed and no log was kept. The
case now prints the pods, the PVs, the node labels, the `describe` of the pod and the tails of the agent
logs when it fails.

## Metrics over HTTPS with cert-manager (2026-12-21)

Run in the test cluster `admin@home`, in a namespace made for it and removed afterwards; the installed release (0.2.1, plain HTTP) was not touched. cert-manager made the certificate: a self-signed `Issuer`, a CA `Certificate`, an `Issuer` from that CA and a `Certificate` with the names of a Service (ECDSA P-256) into the Secret `metrics-tls`. A pod mounted the Secret at `/etc/xfsprovisioner/metrics-tls` and ran a small server built from `internal/observe` of `main` (the server of both programs, with `--metrics-tls-cert` and `--metrics-tls-key`), with liveness and readiness probes with `scheme: HTTPS`. The real agent and provisioner were not used: the agent needs an XFS volume, and a second provisioner would share the PVCs of the installed one.

- The pod became `1/1 Ready`: the kubelet's HTTPS probes pass without checking the certificate.
- A scraper pod with `curl --cacert` (the `ca.crt` of the CA) and the name of the Service: `200`, certificate verified, TLS 1.3, the metrics present. Without trusting the CA: curl exit 60 (the certificate is not trusted). A plain `http://` request to the port: `400`, not served. A client limited to TLS 1.1: handshake refused (curl exit 35).
- Renewal: the Secret was deleted, cert-manager made a new one (new serial number, new end date), and after about a minute the server showed the new certificate to new connections; the pod was not restarted (restart count 0).
- The chart rendered with `metrics.tls.secretName=metrics-tls` and a server-side dry run against the cluster accepted all 12 objects.

**Not run:** the real agent and provisioner with TLS in a cluster, Prometheus as the scraper (its `tls_config` and the name it asks for), an upgrade of the installed release to a version with the flags, and a certificate that cert-manager renews by itself on its schedule (the Secret was deleted by hand instead).

## Fuzzing (2026-12-16)

The seed inputs are in the code (`f.Add`) and are replayed by every `go test`. `tools/fuzz.py` runs each `FuzzXxx` target (one at a time: the tool takes
one target for each run) and divides `--seconds` between them. It replays the regression inputs first, keeps the corpus of each target in `--corpus` (`<package>.<FuzzXxx>/`; an empty one is
seeded from `testdata/fuzz/`), moves each failing input from `testdata/fuzz/<target>/` of the package to `--crashes`, and writes one JUnit case for each target with the properties
`seconds_requested`, `seconds_measured`, `execs` and `corpus_files`. The exit code is 0 only when nothing failed and every target measured at least 90 % of its share; a target that
does not end 5 minutes after its share is killed and fails. The workflow `fuzz` runs it with 180 seconds for all the targets on every pull request (and by hand with the seconds you give; it keeps no corpus on GitHub).
The weekly run of 10800 seconds is a job of CiNim (trigger `fuzz-xfsprovisioner-weekly`, Go 1.27.5 image), which keeps the corpus on a volume; it ran on the shared Buildbot fuzz project before. The first Buildbot run passed on 2026-12-21 (6 targets, 600 s each, no failure, read from its JUnit file), and the `schedule:` of the workflow was removed after it. The first run on CiNim passed on 2026-12-27 (run `s1_1k3gd5me109`, ended 01:57 UTC; 6 targets, 1800 s requested and 1800 to 1802 s measured each, no failure, about 279 million executions, no crash; the corpus restored from Buildbot 1423 files, saved 1775 files; read from its JUnit file by the CiNim session, which reported it to us: not read from CiNim here). Not run: a second CiNim run, and the corpus after a restart of a node. A failing
input is committed to `testdata/fuzz/<target>/` of its package with the fix and is then a regression test. `tools/fuzz_test.py` tests the script's own rules (the verdict, the folders).

Targets: `FuzzParseSize` (volume), `FuzzParse` (class: StorageClass parameters), `FuzzParseMovedFrom` (api), `FuzzParseJournal` (provisioner), `FuzzParse` (mountinfo), `FuzzModuleConfigPath` (door).
The input that the program does not read this way, and so has no target: the output of `xfs_quota` (the program uses the quota system calls, not the text), and the rsync stream (the program
does not parse it: rsync does).

**Run on 2026-12-16** on a workstation, 20 to 30 seconds for each target: the first run found that `ParseSize` accepted `1E` and refused the same number written out (fixed:
a size above 1 PiB is refused in every notation); the other five targets found nothing (13.9 million executions of `ParseMovedFrom`, 3.1 million of `class.Parse`, 6.3 million of mountinfo,
0.3 million of the journal, 0.5 million of the door's path in 20 to 56 seconds). **Not run on 2026-12-16:** the weekly run of 30 minutes for each target, the workflow on GitHub, and a fuzz target of the door's
first line (a token and a volume name: split on a space, nothing more).

**The weekly run of 2026-12-16 on GitHub failed** on `FuzzParseSize` after 62 seconds: `resource.ParseQuantity` does not return for `11E5899906842824`. The input was in the artifact of
the run only; it was never committed. It is now `internal/volume/testdata/fuzz/FuzzParseSize/6b10ab47a481b4b0` and `ParseSize` refuses an exponent above 1000 (PR 32, 2026-12-20).
**Run on 2026-12-20** with the new contract, on a workstation: `--seconds 60` for the six targets, 0 failed, each target 10 to 11 seconds, 74 thousand to 5.9 million executions; a
temporary target that fails on an input with `x` gave exit 1, left the input in `--crashes/internal_volume.FuzzZZ/` and left the checkout clean. **Not run:** the contract on GitHub or on
Buildbot, a run longer than 90 seconds, and the replay of a crash from an earlier run.
## Soak test with chaos (`tools/cluster_soak.py`, 2026-12-15)

For the hours it runs, one worker creates and deletes volumes without a move, and five move a volume each: the move is normal, cancelled in the
middle, started after the workload stopped early, or cut by the deletion of the PVC. Every few minutes (1 to 4) a program is killed with `kill -9`
(an agent with its rsync, the provisioner, or an agent and the provisioner) and started again. After each move a new pod checks the data: sha256 of random
files, a hard link, a sparse file, and a log with one numbered line per 0.3 s (a line the workload had acknowledged must be there, and the numbers have
no gap). Every minute it checks the time rules (a directory that no PV accounts for is removed after `orphanTTL`, `moved-from` goes at `rollbackTTL`, both counted from the
last start of the program, because the orphan clock and the rollback queue are in memory), the programs' logs for `panic`, `DATA RACE` and `fatal error`, and it writes
RSS, threads and descriptors of the agents to `soak-samples.csv`. At the end, with the load stopped, it checks that nothing is left (PVs, directories on the nodes,
`kept_volumes`, `orphan_dirs`), that the nodes are labelled, and that the descriptors did not grow by more than 50. The time of the load is counted by the test itself
(a tick of more than a minute by the wall clock is a finding and is not counted); the result line says `load X of Y h`.

`--context ""` is the cluster the program runs in (a ServiceAccount; the Buildbot worker). `--rsync-binary` takes a static rsync where there is no docker.
`--pause-installed` pauses the installed agents of the chart for the run and restores them at its end; `--restore-installed-only` only restores them.

**What it found (2026-12-15, trial runs of 12 and 15 minutes, then about 40 minutes of the 8 hour run):**
- A cancelled move left its incoming directory, marked with the UID of the PV of that time. A later move to another node replaced the PV, and then a move to the first node
  failed with `belongs to PV "incoming:..." not "incoming:..."` until `orphanTTL`. Fixed in `internal/agent/move.go` (the stale incoming directory is removed and made again),
  with `TestStaleIncomingDirectoryOfACancelledMoveIsMadeAgain`, which fails on the old code.
- Not a fault, now in the checks: the orphan clock is in memory, so an agent that restarts more often than `orphanTTL` never removes its orphans.
- A move back to a node that still holds `<dir>.moved` of an older move is refused (`exists on node ... the rollback copy of an older move?`): 17 of 197 moves. The test allows it
  as a documented refusal; it is a limit of the design, not a bug.

**Run:** the 8 hour run of 2026-12-15 was started from a laptop, which slept after 40 minutes; the clock said 8 hours and the load had run for about 40 minutes (180 moves done, 461 pod verifications,
18 kills, no finding). **A full 8 hour run has not been made.** The end checks (everything removed, `kept_volumes` 0) were never seen to pass on a full run. Not covered: the race detector
(the programs are static binaries; `-race` stays in the unit tests), a kill of both agents of one move, a node restart, a loss of the network.
