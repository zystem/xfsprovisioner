# The gocyclo baseline

Kind: reference. The limit of `gocyclo` is 15 ([../.golangci.yml](../.golangci.yml)). When the file was made
(2026-12-17, on `de55558`) 21 functions were over it: 12 in the code and 9 in the tests. They are the
**baseline**: `new-from-rev` in `.golangci.yml` names that commit, and `golangci-lint` asks for the complexity of a function
only when the line of its declaration has changed since then. Every other linter of the file (`govet`, `staticcheck`,
`ineffassign`, `errcheck`, `misspell`, `unused`, `gosec`, `gofmt`) was mended and has no baseline.

The baseline is not a way to raise the limit. It gets shorter with each refactoring, and the setting `new-from-rev` is
removed when no function is left on the list. A function that is not on the list and goes over 15 fails the check.
The complexity below is the one `gocyclo` reported on that day (not run again after a refactoring).

## In the code

| File | Function | Complexity |
|---|---|---|
| `internal/class/class.go` | `Parse` | 45 |
| `internal/agent/agent.go` | `(*Agent).cleanup` | 39 |
| `cmd/agent/main.go` | `main` | 35 |
| `internal/volume/volume.go` | `(*Store).ensure` | 35 |
| `internal/provisioner/move.go` | `(*Provisioner).SyncMove` | 28 |
| `internal/preflight/preflight.go` | `Check` | 22 |
| `internal/agent/source.go` | `(*Agent).sourceStep` | 20 |
| `internal/provisioner/provisioner.go` | `(*Provisioner).SyncPVC` | 19 |
| `internal/agent/move.go` | `(*Agent).prepareIncoming` | 18 |
| `internal/volume/cleanup.go` | `(*Store).PruneOlder` | 18 |
| `internal/provisioner/move.go` | `(*Provisioner).switchPV` | 16 |
| `internal/volume/cleanup.go` | `(*Store).Remove` | 16 |

## In the tests

| File | Function | Complexity |
|---|---|---|
| `internal/provisioner/move_test.go` | `TestSwitchMakesTheNewPV` | 37 |
| `internal/volume/fs_integration_test.go` | `TestRenameKeepsTheMarkerAndTheLimit` | 22 |
| `internal/class/fuzz_test.go` | `FuzzParse` | 18 |
| `internal/provision/provision_test.go` | `TestNewPV` | 18 |
| `internal/volume/fs_integration_test.go` | `TestScanRebuildsTableAndMarker` | 18 |
| `internal/volume/fs_integration_test.go` | `TestPruneOlderRemovesOnlyOldFiles` | 18 |
| `internal/class/class_test.go` | `TestMoveParameters` | 16 |
| `internal/volume/fs_integration_test.go` | `TestEnsureCreatesAndIsIdempotent` | 16 |
| `internal/volume/fs_integration_test.go` | `TestIncomingDirectoryIsAdoptedByTheNewPV` | 16 |
