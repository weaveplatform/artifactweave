package clienttest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestUnitNPMClientVersions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		client string
		node   string
		npm    string
		err    string
	}{
		{name: "bundled patch update", client: "npm", node: npmNodeVersion, npm: "11.21.3"},
		{name: "bundled minor update", client: "npm", node: npmNodeVersion, npm: "11.99.0"},
		{name: "held explicit pin", client: "npm 12", node: npm12NodeVersion, npm: npm12Version},
		{name: "wrong bundled Node", client: "npm", node: "1.0.0", npm: "11.21.3", err: "expected exact Node"},
		{name: "swapped image", client: "npm 12", node: npmNodeVersion, npm: "11.21.3", err: "expected exact Node"},
		{name: "wrong bundled major", client: "npm", node: npmNodeVersion, npm: "12.2.1", err: "expected npm major 11"},
		{name: "wrong held major", client: "npm 12", node: npm12NodeVersion, npm: "13.0.0", err: "expected npm major 12"},
		{name: "wrong held patch", client: "npm 12", node: npm12NodeVersion, npm: npm12Version + "1", err: "expected exact npm"},
		{name: "missing npm", client: "npm", node: npmNodeVersion, err: "expected npm major 11"},
		{name: "unknown lane", client: "other", err: "unknown npm client lane"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := fmt.Sprintf(`{"node":%q,"npm":%q}`, tc.node, tc.npm)
			actual, err := CheckNPMVersions(tc.client, []byte(output))
			if tc.err == "" {
				if err != nil || actual.Node != tc.node || actual.NPM != tc.npm {
					t.Fatalf("expected concrete client versions, got %+v: %v", actual, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("expected error containing %q, got %v", tc.err, err)
			}
		})
	}
	t.Run("invalid JSON", func(t *testing.T) {
		if _, err := CheckNPMVersions("npm", []byte(`{`)); err == nil {
			t.Fatal("accepted malformed version output")
		}
	})
}

func TestAccNPMClientImageVersions(t *testing.T) {
	selected := strings.Split(os.Getenv("ARTIFACTWEAVE_NPM_PREFLIGHT_CLIENTS"), ",")
	if !slices.Contains(selected, "node") && !slices.Contains(selected, "npm12") {
		t.Skip("no npm image was selected for preflight")
	}
	for _, lane := range []struct {
		key      string
		client   string
		imageEnv string
	}{
		{key: "node", client: "npm", imageEnv: "ARTIFACTWEAVE_NODE_IMAGE"},
		{key: "npm12", client: "npm 12", imageEnv: "ARTIFACTWEAVE_NPM12_IMAGE"},
	} {
		if !slices.Contains(selected, lane.key) {
			continue
		}
		t.Run(lane.key, func(t *testing.T) {
			image := os.Getenv(lane.imageEnv)
			if image == "" {
				t.Fatalf("missing %s for %s version preflight", lane.imageEnv, lane.client)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			output, err := exec.CommandContext(ctx,
				"docker", "run", "--rm", "--pull=never", "--network=none", "--entrypoint", "npm", image, "version", "--json",
			).CombinedOutput()
			if err != nil {
				t.Fatalf("probe %s image %s: %v: %s", lane.client, image, err, output)
			}
			actual, err := CheckNPMVersions(lane.client, output)
			t.Logf("%s image %s reports npm=%s node=%s", lane.client, image, actual.NPM, actual.Node)
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
