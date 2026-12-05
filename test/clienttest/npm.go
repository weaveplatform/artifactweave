package clienttest

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
)

// tools/depsync updates this from node.Dockerfile. The digest pins bundled npm.
const npmNodeVersion = "26.14.0"

var (
	npmRelease     = regexp.MustCompile(`^([0-9]+)\.[0-9]+\.[0-9]+$`)
	errNPMVersions = errors.New("npm client version check failed")
)

// NPMVersions are the concrete versions reported by npm version --json.
type NPMVersions struct {
	Node string `json:"node"`
	NPM  string `json:"npm"`
}

// tools/depsync updates these from the held lane's Dockerfile.
const (
	npm12NodeVersion = "24.22.3"
	npm12Version     = "12.2.1"
)

// CheckNPMVersions verifies the exact Node release and the selected npm lane.
func CheckNPMVersions(client string, output []byte) (NPMVersions, error) {
	var actual NPMVersions
	var wantNode, wantMajor, wantNPM string
	switch client {
	case "npm":
		wantNode, wantMajor = npmNodeVersion, "11"
	case "npm 12":
		wantNode, wantMajor, wantNPM = npm12NodeVersion, "12", npm12Version
	default:
		return actual, fmt.Errorf("%w: unknown npm client lane %q", errNPMVersions, client)
	}
	if err := json.Unmarshal(output, &actual); err != nil {
		return actual, fmt.Errorf("decode %s version output: %w", client, err)
	}
	if actual.Node != wantNode {
		return actual, fmt.Errorf("%w: %s reports Node %q, expected exact Node %s", errNPMVersions, client, actual.Node, wantNode)
	}
	parts := npmRelease.FindStringSubmatch(actual.NPM)
	if len(parts) == 0 || parts[1] != wantMajor {
		return actual, fmt.Errorf("%w: %s reports npm %q, expected npm major %s", errNPMVersions, client, actual.NPM, wantMajor)
	}
	if wantNPM != "" && actual.NPM != wantNPM {
		return actual, fmt.Errorf("%w: %s reports npm %q, expected exact npm %s", errNPMVersions, client, actual.NPM, wantNPM)
	}
	return actual, nil
}
