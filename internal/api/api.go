// Package api holds the names that the provisioner and the agent share.
package api

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Group is the API group of the labels and annotations. It is a placeholder
// until the owner picks a real domain.
const Group = "xfsprovisioner.example"

const (
	// ProvisionerName is the value of StorageClass.provisioner.
	ProvisionerName = Group + "/node-local"

	// LabelReady is the node label: "true" when the node can give out volumes.
	LabelReady = Group + "/ready"

	// AnnSize is the annotation of a PVC (the size the owner wants) and of a PV
	// (the size at provisioning), a Kubernetes quantity or a number of bytes.
	AnnSize = Group + "/size"

	// AnnAckPrefix starts the PV annotation that an agent writes when its
	// directory exists: "ack.<group>/<node>" = applied limit in bytes.
	AnnAckPrefix = "ack." + Group + "/"

	// AnnNode is the PV annotation that pins a volume to one node (the node
	// name). A PV without it is a floating volume: every ready node serves it.
	AnnNode = Group + "/node"

	// AnnMovedFrom is the PV annotation of a volume that was moved to this
	// node: "<node>:<directory>:<old PV UID>". The agent of <node> keeps the
	// directory that has the old UID as a rollback copy while a PV says so
	// (SPEC 5.5, step 6).
	AnnMovedFrom = Group + "/moved-from"

	// The move of a volume to another node (SPEC 5.5). On the PVC: the caller
	// sets AnnMoveTo (and AnnMoveConfirm); the provisioner writes AnnMoveState and
	// AnnMoveJournal.
	AnnMoveTo      = Group + "/move-to"
	AnnMoveState   = Group + "/move-state"
	AnnMoveConfirm = Group + "/move-confirm"
	AnnMoveJournal = Group + "/move-journal"

	// On the PV, written by the provisioner so that the agents need not read the PVC:
	// the accepted target and the state (the same words as on the PVC).
	AnnMoveTarget = Group + "/move-target"
	// AnnMovedAt is the time (RFC 3339) at which the new PV of a moved volume was
	// made; the rollback copy is kept for rollbackTTL from then.
	AnnMovedAt = Group + "/moved-at"
	// Signals of the agents on the PV (SPEC 5.5): the source agent writes
	// AnnMovePassesDone (the number of finished passes while the pod runs),
	// AnnMoveSourceIdle (the time since when no pod of the node uses the PVC; the
	// directory is renamed after it) and AnnMoveFinalDone (the last pass is finished);
	// either agent writes AnnMoveError (a reason) when it cannot go on.
	// AnnMoveIncoming is written by the agent of the target node when the incoming directory
	// and the door are ready: its value is the name of that node.
	AnnMoveIncoming = Group + "/move-incoming"
	// The door of the agent of a node (SPEC 6.9), on the Node: the SHA-256 fingerprint of its
	// TLS certificate (hex) and the port; the address is the internal IP of the node.
	AnnDoorFingerprint = Group + "/door-fingerprint"
	AnnDoorPort        = Group + "/door-port"
	AnnMovePassesDone  = Group + "/move-passes-done"
	AnnMoveSourceIdle  = Group + "/move-source-idle"
	AnnMoveFinalDone   = Group + "/move-final-done"
	AnnMoveError       = Group + "/move-error"

	// AnnSelectedNode is the standard PVC annotation that the scheduler sets
	// for a class with volumeBindingMode WaitForFirstConsumer.
	AnnSelectedNode = "volume.kubernetes.io/selected-node"

	// LabelHostname is the standard node label that a pinned PV selects on.
	LabelHostname = "kubernetes.io/hostname"

	// AnnProvisionedBy is the standard annotation that marks a PV as made by
	// an external provisioner.
	AnnProvisionedBy = "pv.kubernetes.io/provisioned-by"
)

// AckKey returns the PV annotation key of a node. An annotation name may have
// at most 63 characters after the slash, so a long node name is cut and a hash
// of the whole name is added.
func AckKey(node string) string {
	if len(node) <= 63 {
		return AnnAckPrefix + node
	}
	h := sha256.Sum256([]byte(node))
	return AnnAckPrefix + strings.TrimRight(node[:50], "-.") + "-" + hex.EncodeToString(h[:6])
}

// ParseMovedFrom splits the value of AnnMovedFrom. The three parts must be
// there and none may be empty; node names, directory names and UIDs have no colon.
func ParseMovedFrom(v string) (node, dir, uid string, ok bool) {
	parts := strings.Split(v, ":")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}
