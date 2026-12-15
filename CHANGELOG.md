# Changelog

## Unreleased

### Added

- Fuzz targets for the parsers of input that the program does not control: the size of a PVC annotation and of a StorageClass parameter, the StorageClass parameters, `moved-from`, the journal of a move (an annotation that the owner of the PVC can write), `/proc/self/mountinfo`, and the path that goes into the configuration of the door's rsync (`internal/*/fuzz_test.go`, run by `tools/fuzz.py`; the workflow `fuzz` runs 30 seconds for each target on every pull request and 30 minutes every week).
- Workflows: `govulncheck` (every pull request, every push to main, every day) and `scorecard` (OpenSSF Scorecard, results published and sent to code scanning). The release job now runs `gh attestation verify` on its own files and images and puts the bundles up as `<file>.intoto.jsonl` (`tools/release_provenance.py`); the claimed level is SLSA Build L2.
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
