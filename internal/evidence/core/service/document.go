package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ociBundle is the top-level type of an OCI evidence bundle, whose schema
// JFrog does not publish (P23 ruling R12).
const ociBundle = "oci.bundle"

// attachmentInput is one entry of a create request's attachments: a file
// already stored in a repository.
type attachmentInput struct {
	Repository string `json:"repository"`
	Path       string `json:"path"`
	SHA256     string `json:"sha256"`
}

// document is a parsed create request.
type document struct {
	raw    []byte
	sha256 string
	// bundle is set for a Sigstore bundle, whose file name and verdict
	// differ; keyHint is then the name it gives its key.
	bundle      bool
	keyHint     string
	envelope    attest.Envelope
	statement   attest.Statement
	attachments []attachmentInput
}

// parseDocument reads a create request's body, which is one of three
// shapes told apart by their own members (research 46, "Body detection").
// Every refusal is a 400 whose text names the fault and nothing read from
// the body.
func parseDocument(raw []byte) (document, error) {
	sum := sha256.Sum256(raw)
	doc := document{raw: raw, sha256: hex.EncodeToString(sum[:])}
	// A map, not a struct: a member is matched by its exact name.
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		return document{}, badRequestf("the request body is not a JSON object")
	}
	var kind string
	if json.Unmarshal(top["type"], &kind) == nil && kind == ociBundle {
		return document{}, badRequestf("evidence of type %s is not supported", ociBundle)
	}
	var err error
	if attest.IsBundle(raw) {
		var b attest.Bundle
		if b, err = attest.ParseBundle(raw); err != nil {
			return document{}, refused(err)
		}
		doc.bundle, doc.envelope, doc.keyHint = true, b.Envelope(), b.KeyHint()
	} else {
		if doc.envelope, err = attest.ParseEnvelope(raw); err != nil {
			return document{}, refused(err)
		}
		if doc.attachments, err = parseAttachments(top["attachments"]); err != nil {
			return document{}, err
		}
	}
	if doc.statement, err = attest.ParseStatement(doc.envelope.Payload); err != nil {
		return document{}, refused(err)
	}
	return doc, nil
}

// refused is attest's refusal as a 400. Its text is written by attest and
// holds nothing from the document; any other error is passed on.
func refused(err error) error {
	if errors.Is(err, kernel.ErrInvalid) {
		return badRequestf("%s", err.Error())
	}
	return err
}

// parseAttachments reads the envelope's top-level attachments: at most
// one, each naming a repository, a path and a SHA-256.
func parseAttachments(raw json.RawMessage) ([]attachmentInput, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var list []attachmentInput
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, badRequestf("the request's attachments are not a list of attachment references")
	}
	if len(list) > 1 {
		return nil, badRequestf("the request has more than one attachment")
	}
	for _, a := range list {
		if a.Repository == "" || a.Path == "" || a.SHA256 == "" {
			return nil, badRequestf("an attachment needs a repository, a path and a sha256")
		}
	}
	return list, nil
}
