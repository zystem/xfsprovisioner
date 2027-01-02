# Changelog

## Unreleased

## 0.2.5 - 2027-01-02

### Fixed

- Two agents on one XFS made each other's node not ready. The preflight probe uses one project ID and one 1 MiB limit for the whole file system (`ProbeProject`), so two probes that ran together spoiled each other: one failed with `probe create file: no space left on device` (the other's data counted against the limit), the other with `writing 2 MiB under a 1 MiB limit gave <nil>` (the first had set the limit back to 0). The agent then took the `ready` label off, and a move was not accepted. Found on 2026-12-31 in the full end-to-end run on 0.2.4 (three cases failed right after the upgrade; the test agents probe every 5 s beside the installed ones; the `preflight failed` lines are in the logs of all three agents). The same happens with two installations on one node. The probe now holds an exclusive `flock` on `.xfsprovisioner-probe.lock` in the expected mount point (or the base path when that is not set) and waits up to 30 s for it; the kernel drops the lock when an agent dies. Agents that see no common folder on the file system are not covered. Checked: a unit test runs eight probes at once and sees at most one inside; another sees the wait end with an error. Not run: the end-to-end run with this change, and two real probes on one XFS (the file system tests run in the job `loop-xfs`).

## 0.2.4 - 2026-12-30

### Fixed

- The agent kept the rollback copy of a volume of another storage class: `keeps` did not check the class, as `Mine`, `movingHere` and `movingAway` do. The effect was small (a directory of its own that no PV of its class names was spared from removal only if a foreign PV named it), but it was the same fault as in 0.2.3. Found by a new test that runs every state of a volume of another class through the agent (a plain and a floating volume, the target and the source of a move, a rollback copy, a released volume): only the rollback copy failed. Without the fix the test fails. Not run: the file system tests on this machine (no XFS: they run in the job `loop-xfs`).
- A push of a move that was cut (the agent of the source node killed in the middle of a pass) could never finish when the partial file and a second copy of it did not fit in the quota of the volume: rsync was run with `--partial` and without `--inplace`, so a new run wrote a second temporary file next to the partial one. Found on 2026-12-29: the end-to-end case "the agent of the source node is killed while it sends a pass" failed on 0.2.2 and 0.2.3 with `No space left on device` on a node with 7.6 GB free (volume 400 Mi, file 300 MB, partial file 200 MB, six runs in a row). `SPEC.md` had tested the resume with `--partial --inplace`; the code did not have `--inplace`. The push now has it, and the test of the arguments pins it. Checked here: with rsync 3.2.7 a resume without `--inplace` makes a second temporary file and with it does not. Not run: the end-to-end case with the fix (needs the agent built from this change in the cluster).

### Changed

- `tools/cluster_e2e.py`: the case "the agent of the source node is killed while it sends a pass" cuts the push where a second copy of the file does not fit in the quota (between a half and four fifths of the 300 MB file) and fails when it did not; the classes of the test have `moveBandwidth=20Mi`, so a pass lasts about 15 s. Checked on 2026-12-30 on `admin@home`: without `--inplace` the case fails (178 MB left on the target, `No space left on device`), with it it passes (181 MB left).

## 0.2.3 - 2026-12-29

### Fixed

- The agent handled the moves of a volume of any storage class: `movingHere` (the target side) and `movingAway` (the source side) did not check the class, as `Mine` does. With two installations in one cluster, or any PV of another class that carries the same `provisioned-by`, an agent checked the path of a foreign volume against its own base path, wrote `move-error` on it and failed its move. Found on 2026-12-28: the 8 move cases of the end-to-end test failed on a cluster where a release was installed (`path /var/mnt/logs/e2e/... is not directly under /var/mnt/logs/scratch`), the same 8 in a second run. Two unit tests; both fail without the fix. Not run: the end-to-end test with the fixed agents installed in the cluster (needs a release with the fix); the file system tests on this machine (no XFS: they run in the job `loop-xfs`).

### Changed

- The list of signers of a release tag in `docs/verifying-releases.md` has the key of the second maintainer (`Juliesergienko`), with the principal `*`. Not run: a tag signed with it, and `git tag -v` with the new list.
- `docs/testing.md` and `fuzz.yml` say that the weekly long fuzz run is a job of CiNim (it was on Buildbot), with the result of its first run on 2026-12-27. Not run: a second run on CiNim.
- The shared workflows of `zystem/ci` are pinned to v0.1.3 (`65abc5d0d9ff159c28c8cafa42d6d30c6a44d706`) instead of v0.1.2 in `scorecard`, `dco`, `go-checks`, `fuzz` and `release`; the new inputs of v0.1.3 are off or empty by default and are not used here. Not run: a release through v0.1.3 (the next release is its first run); the pull-request checks are the first run of the other four.

## 0.2.2 - 2026-12-24

### Added

- The metrics server of both programs can serve HTTPS: `--metrics-tls-cert` and `--metrics-tls-key` (TLS 1.2 or later; the files are read again when they change, so a renewed certificate needs no restart; one flag alone or an unreadable file stops the program at the start). The chart value `metrics.tls.secretName` (a Secret with `tls.crt` and `tls.key`) sets the flags, mounts the Secret and switches the probes to HTTPS. The default stays plain HTTP, so an upgrade changes nothing. There is no client certificate check. Tests: the server over a real TLS connection, a renewed certificate, a broken file, the flags. Run on 2026-12-21 in a test cluster with a certificate from cert-manager (the HTTPS probes, a verified scrape, a refused plain request, a renewed certificate without a restart; see `docs/testing.md`); not run: the real agent and provisioner with TLS, and Prometheus as the scraper.
- `tests/logtest/` (the log tests: pods write numbered lines to files on node-scratch volumes, fluent-bit ships them to a test VictoriaLogs, and after a kill, an OOM, an eviction, a move, fluent-bit or VictoriaLogs down and a full quota everything that reached the disk must be in VictoriaLogs) and `examples/log-generator.yaml` (a pod that writes logs until it hits the quota) were kept only on one machine and are now in the repository. Last full run 2026-12-13: 12 of 12 scenarios; not run again for this change.
- `GOVERNANCE.md` names the second maintainer (`Juliesergienko`, write access) and has the table "If one maintainer cannot go on": each task, what it needs and who can do it. The five required checks (with `dco`) are named there. A release by the second maintainer was not tried.
- `tools/fuzz.py` takes a fifth flag, `--cache DIR` (asked for by the Buildbot session): the Go build cache and the module cache, with the toolchain of go.mod, go there and are fetched before the first target runs; the folder may be wiped at any time. Run on 2026-12-20 for `FuzzParseSize` with an empty cache: exit 0, 1.3 GiB of build cache and 0.5 GiB of modules; the corpus folder stayed 1.2 MiB.
- `tools/fuzz.py` takes the contract that every repository of the project uses: `--seconds N` (for all the targets together), `--corpus DIR`, `--crashes DIR` and `--junit FILE`. It replays the regression inputs first, keeps the corpus of each target, moves failing inputs out of the checkout into `--crashes`, kills a target that hangs, and writes JUnit with `seconds_requested`, `seconds_measured`, `execs` and `corpus_files`; the exit code needs every target to measure 90 % of its share. The workflow `fuzz` uses it (pull requests 180 s for all, the weekly run 10800 s) and uploads the crashes. `tools/fuzz_test.py` tests its rules.
- golangci-lint (`.golangci.yml` with an explicit list of linters: `govet`, `staticcheck`, `ineffassign`, `errcheck`, `gocyclo`, `misspell`, `unused`, `gosec`, `gofmt`), as a check of `tools/code_checks.py` and in its own workflow `golangci-lint` (every pull request, every push to main, every week). The first run found 110 things: 65 unchecked errors and 24 `gosec` findings were mended or, where the code is right (the `unsafe` calls of the quota ioctls, the pinned TLS check of the door), marked with a `//nolint` and its reason. 21 functions over the `gocyclo` limit of 15 are the baseline in [docs/gocyclo-baseline.md](docs/gocyclo-baseline.md).
- `tools/cluster_e2e.py`: a failed case that kills an agent now also reports, for each node, the free space and the size of each directory of the test, the node conditions (`DiskPressure`), the pods that are being deleted and the events of the namespace. The full run on the tag `v0.2.1` on 2026-12-19 had two such failures (an `ENOSPC` on the receiving node and a pod that did not go away) that the agent logs did not explain and that did not come back in a second run of the kill cases.

### Changed

- The release is signed and published by the shared workflow `release-program.yml` of `zystem/ci` v0.1.2 (pinned by commit hash), called by the job `release` of `release.yml` after the job `build`, which tests, builds, pushes the two images and the chart and uploads the files. `tools/release.py` no longer signs or makes the GitHub release (`--stage finish` is `--stage chart`); `tools/release_provenance.py` is removed; `tools/sbom_post.py` writes the SBOM of `tools/sbom.py` over the one that the workflow makes. The signer of a release changes from `release.yml` of this repository to `release-program.yml` of `zystem/ci` (the commands for both are in `docs/verifying-releases.md`); the files of a release are now one `SHA256SUMS` with `SHA256SUMS.sigstore.json` and `<file>.intoto.jsonl` for each file, and no `.sha256` or `.sigstore.json` for each file. Build L2 as before. Not run: a release this way; the first one is the test.
- The weekly fuzz run no longer starts from GitHub (`schedule:` removed from `fuzz.yml`): the shared Buildbot fuzz project runs `tools/fuzz.py` with the corpus on its volume, and its first run passed on 2026-12-21. The job `fuzz` stays for a run by hand; the short run of a pull request is unchanged.
- The workflows `scorecard`, `dco`, `go-checks` (govulncheck and golangci-lint, which were two files) and the fuzz run of a pull request now call the shared workflows of `zystem/ci` v0.1.2, pinned by commit hash; only the triggers and the tool versions are here, and the fuzz run of a pull request keeps the Go caches with `cache: true`; `go-checks` has `fetch-depth: 0` for the baseline of `new-from-rev`. The check names change to `<job> / <called job>` (for example `dco / Signed-off-by`), so the required check `dco` of the ruleset must be renamed in a settings change that the owner makes. `tools/fuzz_test.py` runs in the `unit` job now. `ci`, `codeql` and `weekly` stay as they were; the weekly fuzz run moved to Buildbot and `release` to the shared release workflow (the two entries above). Not run: the new workflows on GitHub (this pull request is their first run).

### Fixed

- `ParseSize` no longer hangs on a size with a huge exponent such as `11E5899906842824`: the Kubernetes quantity parser did not end for it (found by `FuzzParseSize` in the weekly run of 2026-12-16, which failed; its failing input is now in `internal/volume/testdata/fuzz/`). An exponent above 1000 in either direction is refused before the library is asked; a size has no use for one.
- The door's temporary rsync configuration was written without looking at the error of the close; the error is now returned. A failed write of `move-error` by the source agent is logged instead of dropped. The door's TLS pin is checked in `VerifyConnection`, which also runs for a resumed session. A `statfs` that reports a block size of 0 or less is refused (`probe_failed`) instead of being converted to a huge size, and a device number too big for `mknod` is refused.

## 0.2.1 - 2026-12-17

### Changed

- The release workflow pushes the two images with its own `docker push` steps (after `docker/login-action`), between the two stages of `tools/release.py` (`--stage build`, `--stage finish`; `--stage all` is the default and does both for a person). The release itself is the same: the same files, the same images, the same signatures. The push was inside the script, where the OpenSSF Scorecard check Packaging could not see it.
- The Go image of both Dockerfiles is pinned by digest (`golang:1.27.5@sha256:...`, the multi-architecture index), as the other images are. `SECURITY.md` has full links to the private reporting page and to the documents it names.

### Fixed

- A size was accepted or refused by the way it was written: `1E` (1 exabyte) was accepted, and `1000000000000000000`, the same number, was refused (the Kubernetes quantity library keeps numbers of 19 digits or more in another form). A size above 1 PiB is now refused in every notation. Found by the new fuzz target `FuzzParseSize`.
- A preflight probe that was killed in the middle left `.xfsprovisioner-probe-<pid>` with its data under the probe's project, which has a limit of 1 MiB. The next probe has another process number, removed only a directory of its own number, and then failed at once with `probe create file: ... no space left on device`: the node stayed `ready=false` and no volume could be made on it until somebody removed the directory. The probe now removes every `.xfsprovisioner-probe-*` directory before it starts. (In a container the agent is usually process 1, so its own name matched; the fault shows when the number changes.) Found by `tools/cluster_soak.py`: one node was not ready for the last hours of the run.
- A confirm (`move-confirm`) or `rollbackTTL` that came before the agent of the new node had taken over the incoming directory dropped `moved-from`, the only place that holds the marker the agent needs for it. The directory stayed marked with the old PV's UID, every sync failed with `belongs to PV "incoming:..."`, and a pod that started then got an empty new directory (the data stayed in the old node's rollback copy). The provisioner now keeps `moved-from` (and the confirm on the PVC) until the new node has acknowledged the PV, and looks again after 5 s. Found by `tools/cluster_soak.py` (1 time in about 2.5 hours of load).
- A move to a node that holds the incoming directory of an earlier, cancelled move of the same volume was refused with `directory ... belongs to PV "incoming:..."` until `orphanTTL`, once another move had replaced the PV. The target agent now removes that stale incoming directory (it has the marker of a PV that is gone) and makes it again. Found by `tools/cluster_soak.py`.

### Added

- CodeQL (`codeql.yml`: every pull request, every push to main, every week): the SAST tool that OpenSSF Scorecard looks for. Dependabot also watches the Dockerfiles.
- Fuzz targets for the parsers of input that the program does not control: the size of a PVC annotation and of a StorageClass parameter, the StorageClass parameters, `moved-from`, the journal of a move (an annotation that the owner of the PVC can write), `/proc/self/mountinfo`, and the path that goes into the configuration of the door's rsync (`internal/*/fuzz_test.go`, run by `tools/fuzz.py`; the workflow `fuzz` runs 30 seconds for each target on every pull request and 30 minutes every week).
- Workflows: `govulncheck` (every pull request, every push to main, every day) and `scorecard` (OpenSSF Scorecard, results published and sent to code scanning). The release job now runs `gh attestation verify` on its own files and images and puts the bundles up as `<file>.intoto.jsonl` (`tools/release_provenance.py`); the claimed level is SLSA Build L2.
- `tools/cluster_soak.py`: a soak test with chaos on a real cluster (volumes created, moved, cancelled and deleted in parallel for hours while the programs are killed at random; data checked after each move; time rules and leaks checked; see `docs/testing.md`). It is meant to run from Buildbot or GitHub, not from a laptop. `tools/cluster_e2e.py` can run in the cluster (`--context ""`) and without docker.

- The agent of the source node of a move (SPEC 5.5, 6.9), so a move now copies the data (still off by default, experimental): it pushes the directory with the rsync of the image through the door of the target node, `movePasses` times while the pod runs (`move-passes-done`), writes `move-source-idle` after `moveQuiet` without a pod, renames the directory to `<directory>.moved`, sends a last pass with `--checksum` (`move-final-done`), and puts the directory back when the move ends without a switch. A run that fails is tried again later; a busy door is waited for; after 8 failures the move fails with `move-error`. New agent flag `--move-token-file` and, in the chart with the door on, a projected token with the audience `xfsprovisioner-move`. The directory store has `Rename`. The agent that has the door on can be the source and the target.

- The agent of the target node of a move (SPEC 5.5, 6.9): for a PV that the provisioner has accepted a move for (`move-target`), it makes the incoming directory (marker `incoming:<old PV UID>`, the limit of the volume, room checked), writes `move-incoming` on the PV or `move-error` when it cannot, and opens the door (`--door-addr`, chart `agent.door.enabled`, off by default; `--door-service-account`, `--rsync`, `--door-temp-dir`) whose policy lets only the agent of the source node write into that one directory. The fingerprint and the port of the door are published on the Node. When the PV has been replaced, the agent adopts the directory for the new PV. The incoming directory is not an orphan while the move runs. The door line now carries the name of the volume (`XFSP_DOOR_VOLUME`). **The agent of the source node does not copy yet.**

- The provisioner half of the move of a volume to another node (SPEC 5.5), **off by default**: `--enable-move` (chart `provisioner.enableMove`). The annotation `move-to` on the PVC of a pinned volume is checked and accepted or refused (`move-state`, Events `MoveStarted` and `MoveRefused`); the states `copying`, `ready-to-stop`, `final-copy` follow signals that the agents write on the PV; the switch replaces the PV by one with the same name on the target node (journal, retain, delete, remove the finalizers, create; every step can be run again after a crash); `move-to` can be removed before the switch to cancel; the old directory is kept as a rollback copy until `rollbackTTL` or `move-confirm`. New StorageClass parameters `movePasses`, `moveQuiet`, `rollbackTTL`, `moveBandwidth`. **The agents do not copy the data yet.**

- The door for moving a volume to another node (SPEC 6.9, step 1 of the move; the move itself is not built and the agent does not start the door yet): the package `internal/door` (a TLS 1.3 listener that checks a ServiceAccount token with `TokenReview`, asks a policy what the sender may write, and runs `rsync --daemon` on the connection with one chrooted write-only module; one session per directory, a limit on the time, the child is killed when the sender is gone), and the mode `agent rsh`, the remote shell of rsync, which connects to the door (`XFSP_DOOR_ADDR`, `XFSP_DOOR_PIN`, `XFSP_DOOR_TOKEN_FILE`).
- The agent image holds a static `rsync` (3.5.2, GPL-3.0-or-later, a separate process; see `THIRD_PARTY.md` and `docs/updating-rsync.md`). It is listed in the SBOM. The image is about 1 MB bigger.

- The agent keeps a directory as a rollback copy, and does not remove it as an orphan, while a PV of the add-on has `xfsprovisioner.example/moved-from=<this node>:<directory>:<old PV UID>` (the guard that the volume move of SPEC 5.5 needs; the move itself is not built). New metrics `xfsprovisioner_kept_volumes` and `xfsprovisioner_kept_volume_age_seconds`.

## 0.2.0 - 2026-12-14

### Changed

- Built with Go 1.27.5 (was 1.26.12). It contains the fix of GO-2026-7038 (`encoding/json`); the VEX statement is now `fixed`. The module needs Go 1.27.5 or newer.

### Changed (breaking)

- **`node-scratch` is now pinned.** Its `volumeBindingMode` is `WaitForFirstConsumer`:
  the volume is made on the node where the first pod is scheduled, the PV can be used
  only there, and a pod that moves is put back on that node or waits. Before, the PV
  could be used on any ready node and a moved pod got an empty directory.
- A second class, `node-scratch-any` (`Immediate`), keeps the old floating behaviour for
  caches. The chart makes it unless `floatingStorageClass.create=false`.
- `node-scratch` accepts `ReadWriteOnce` as well as `ReadWriteOncePod`; several pods on the pinned node share the volume. The floating class stays `ReadWriteOncePod` only.
- New Event `NodeNotReady`; the provisioner needs `get` on nodes and `patch` on PVCs
  (the chart's RBAC has them); `--storage-class` takes a comma-separated list.

Upgrading from 0.1.0: `volumeBindingMode` cannot be changed, so delete the class first
and let `helm upgrade` make it again: `kubectl delete storageclass node-scratch`. PVs
and PVCs made by 0.1.0 stay, are floating, and keep working. PVCs that you create after
the upgrade are pinned.

Release files: the images `ghcr.io/zystem/xfsprovisioner-agent:0.2.0` and
`ghcr.io/zystem/xfsprovisioner-provisioner:0.2.0`, the chart
`oci://ghcr.io/zystem/charts/xfsprovisioner` version 0.2.0, the two static binaries, an
SBOM and a VEX document, all signed ([docs/verifying-releases.md](docs/verifying-releases.md)).

Fixed: GO-2026-7038 in the Go standard library (`encoding/json`), by building with Go 1.27.5.

## 0.1.0 - 2026-12-12

First release. Agent (preflight, directories, project quota, orphan cleanup,
`maxFileAge`), provisioner (leader election, acks), metrics and health, Helm
chart, images, documents and document tests.

Release files: the images `ghcr.io/zystem/xfsprovisioner-agent:0.1.0` and
`ghcr.io/zystem/xfsprovisioner-provisioner:0.1.0`, the chart
`oci://ghcr.io/zystem/charts/xfsprovisioner` version 0.1.0, the two static
binaries, an SBOM and a VEX document, all signed; how to verify them is in
`docs/verifying-releases.md`.

Built with Go 1.26.12. No publicly known vulnerability was fixed in this release,
and `govulncheck` reports none that the code calls.
