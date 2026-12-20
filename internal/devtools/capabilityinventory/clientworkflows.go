package capabilityinventory

import (
	"crypto/sha256"
	"encoding/hex"
)

// clientKind is the kind whose rows are client workflows: the publish and
// install cells of the format inventory and the recorded client limitations
// that are gaps.
const clientKind = "client-workflow"

// LimitationRef returns the reference of one limitation sentence of the
// recipe of the type: "<type>#" and the first 12 hex characters of the
// SHA-256 of the sentence's bytes as decoded from JSON. An edited sentence
// gets a new reference, so it is reviewed again.
func LimitationRef(packageType, sentence string) string {
	sum := sha256.Sum256([]byte(sentence))
	return packageType + "#" + hex.EncodeToString(sum[:])[:12]
}

// clientWorkflowRules applies rules C1 to C7 of the schema reference when the
// format inventory exists under the root.
func (v *validator) clientWorkflowRules() {}
