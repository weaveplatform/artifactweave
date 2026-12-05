package app

import (
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	retmodel "github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

const (
	smartArchiveRunBase = smartArchivePolicyBase + "/runs"
	smartArchiveRunPath = smartArchiveRunBase + "/{runId}"
	smartForceDisable   = smartArchivePolicyBase + "/forceDisableAll"
	smartForceStop      = smartArchiveRunBase + "/forceStopAll"
	smartArchiveCSV     = smartArchiveRunBase + "/downloadReport"
	smartArchiveSummary = smartArchiveRunBase + "/summaryReports"
	smartStopAction     = `{"action":"stop"}`
)

func smartArchiveRunMatrix() []matrixRow {
	const trigger = "PUT " + smartArchivePolicy + "/run"
	const policyPath = smartArchivePolicyBase + "/smart-matrix-{p}/run"
	seedPolicy := func(t *testing.T, f *matrixFixture, principal string) {
		t.Helper()
		storekit.Must(t, f.db.Archive().CreatePolicy(t.Context(), retmodel.ArchivePolicy{
			Key: "smart-matrix-" + principal, Family: retmodel.ArchiveSmartV2, Enabled: true,
			Generation: "smart-matrix-generation",
		}))
	}
	seedRun := func(t *testing.T, f *matrixFixture, _ string) {
		t.Helper()
		run := storekit.Get[retmodel.ArchiveExecution](t)(f.db.Archive().CreateExecution(t.Context(), retmodel.ArchiveExecution{
			PolicyFamily: retmodel.ArchiveSmartV2, PolicyKey: "smart-matrix-history",
			Kind: retmodel.ExecutionArchive, State: retmodel.ExecutionFailed,
		}))
		storekit.Must(t, f.db.ArchiveRuns().CreateRun(t.Context(), retmodel.ArchiveRunState{
			RunID: run.ID, NextUnit: 1, Reason: retmodel.ArchiveColdUnavailable,
			Snapshot: retmodel.ArchiveRunSnapshot{
				Policy:     retmodel.ArchivePolicy{Key: run.PolicyKey, Generation: "matrix-generation"},
				SelectedAt: time.Unix(1000, 0).UTC(),
			},
		}))
	}
	return []matrixRow{
		row(trigger, policyPath, "", administrators, 200).seeding(seedPolicy),
		at("PUT "+smartForceDisable, "", administrators, 200),
		at("PUT "+smartForceStop, "", administrators, 202),
		row("PUT "+smartArchiveRunPath, smartArchiveRunBase+"/1", smartStopAction, administrators, 202).seeding(seedRun),
		row("GET "+smartArchiveCSV, smartArchiveCSV+"?policyKey=smart-matrix-history&runId=1", "", administrators, 200).seeding(seedRun),
		row("GET "+smartArchiveSummary, smartArchiveSummary+"?triggerId=1", "", administrators, 200).seeding(seedRun),
	}
}

func smartArchiveRunStatusRows() []statusCase {
	const key = "smart-run-status"
	const policyPath = smartArchivePolicyBase + "/" + key
	const trigger = "PUT " + smartArchivePolicy + "/run"
	const missingRun = smartArchiveRunBase + "/1234567"
	const missingCSV = smartArchiveCSV + "?policyKey=" + key + "&runId=1234567"
	const missingSummary = smartArchiveSummary + "?triggerId=1234567"
	return []statusCase{
		{"POST " + smartArchivePolicy, policyPath, "admin", archivePolicyBody(key, smartArchivePolicyFields), 201},
		{"POST " + smartArchivePolicy + "/enablement", policyPath + "/enablement", "admin", `{"enabled":true}`, 200},
		{trigger, policyPath + "/run", "admin", "", 200},
		{trigger, policyPath + "/run?dryRun=%ZZ", "admin", "", 400},
		{trigger, policyPath + "/run", "user", "", 403},
		{trigger, policyPath + "/run", "", "", 401},
		{"PUT " + smartForceDisable, smartForceDisable, "admin", "", 200},
		{"PUT " + smartForceDisable, smartForceDisable, "user", "", 403},
		{"PUT " + smartForceDisable, smartForceDisable, "", "", 401},
		{"PUT " + smartForceStop, smartForceStop, "admin", "", 202},
		{"PUT " + smartForceStop, smartForceStop, "user", "", 403},
		{"PUT " + smartForceStop, smartForceStop, "", "", 401},
		{"PUT " + smartArchiveRunPath, missingRun, "admin", smartStopAction, 404},
		{"PUT " + smartArchiveRunPath, missingRun, "admin", `{"action":"pause"}`, 400},
		{"PUT " + smartArchiveRunPath, missingRun, "user", smartStopAction, 403},
		{"PUT " + smartArchiveRunPath, missingRun, "", smartStopAction, 401},
		{"GET " + smartArchiveCSV, missingCSV, "admin", "", 404},
		{"GET " + smartArchiveCSV, smartArchiveCSV + "?policyKey=" + key + "&runId=0", "admin", "", 400},
		{"GET " + smartArchiveCSV, missingCSV, "user", "", 403},
		{"GET " + smartArchiveCSV, missingCSV, "", "", 401},
		{"GET " + smartArchiveSummary, missingSummary, "admin", "", 404},
		{"GET " + smartArchiveSummary, smartArchiveSummary + "?triggerId=0", "admin", "", 400},
		{"GET " + smartArchiveSummary, missingSummary, "user", "", 403},
		{"GET " + smartArchiveSummary, missingSummary, "", "", 401},
	}
}
