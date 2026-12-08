package acceptance

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/cucumber/godog"
)

// registerReplicationWorkers adds the steps of the replication worker
// scenario (HOOK-12): push replication between the two fixture-owned
// instances, run to a chosen status, and the files the peer then holds.
func (w *world) registerReplicationWorkers(sc *godog.ScenarioContext) {
	sc.Step(`^ordinary push replication to the replication peer is configured$`, w.configurePushToPeer)
	sc.Step(`^push replication of "([^"]*)" settles with status "([^"]*)"$`, w.pushSettlesWith)
	sc.Step(`^the replication peer's "([^"]*)" holds "([^"]*)" but not "([^"]*)"$`, w.peerHoldsButNot)
}

// configurePushToPeer configures the fixture's ordinary push pair: the
// owner's p11-generic-owner pushes selected/** to the peer's
// p11-generic-peer.
func (w *world) configurePushToPeer() error {
	_, err := w.configureReplicationPair("push", "generic")
	return err
}

// pushSettlesWith runs repository's replication of selected once and waits
// until its status is final: want, or a failure.
func (w *world) pushSettlesWith(repository, want string) error {
	if _, err := replicationFixtureRequest(w, http.MethodPost, "/artifactory/api/replication/execute/"+repository+"/selected", "[]", http.StatusAccepted); err != nil {
		return err
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		body, err := replicationFixtureRequest(w, http.MethodGet, "/artifactory/api/replication/"+repository, "", http.StatusOK)
		if err != nil {
			return err
		}
		var status struct {
			Status  string `json:"status"`
			Targets []struct {
				Status string `json:"status"`
			} `json:"targets"`
		}
		if err := json.Unmarshal(body, &status); err != nil {
			return fmt.Errorf("replication status: %w", err)
		}
		current := status.Status
		if len(status.Targets) == 1 {
			current = status.Targets[0].Status
		}
		switch current {
		case want:
			return nil
		case "incomplete", "never_run":
		default:
			return fmt.Errorf("replication of %s reported %q, want %q", repository, current, want)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("replication of %s did not settle within 30s", repository)
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-w.t.Context().Done():
			return fmt.Errorf("replication fixture was cancelled")
		}
	}
}

// peerHoldsButNot checks the peer's repository: held is there, absent is
// not.
func (w *world) peerHoldsButNot(repository, held, absent string) error {
	if w.replicationPeer == nil {
		return fmt.Errorf("replication peer is not running")
	}
	if _, err := replicationFixtureRequest(w.replicationPeer, http.MethodGet, "/artifactory/"+repository+"/"+held, "", http.StatusOK); err != nil {
		return err
	}
	_, err := replicationFixtureRequest(w.replicationPeer, http.MethodGet, "/artifactory/"+repository+"/"+absent, "", http.StatusNotFound)
	return err
}
