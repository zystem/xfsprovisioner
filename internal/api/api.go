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
