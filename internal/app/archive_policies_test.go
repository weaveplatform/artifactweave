package app

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

const (
	legacyArchivePolicyBase = "/artifactory/api/retention/archive/policies"
	smartArchivePolicyBase  = "/artifactory/api/archive/v2/packages/policies"
	legacyArchivePolicy     = legacyArchivePolicyBase + "/{policyKey}"
	smartArchivePolicy      = smartArchivePolicyBase + "/{policyKey}"

	legacyArchivePolicyFields = `"enabled":false,"cronExp":"0 0 2 * * ?","searchCriteriaForm":{}`
	smartArchivePolicyFields  = `"searchCriteria":{"packageTypes":["npm"],"repos":["**"],"includedPackages":["**"]}`
)

func archivePolicyMatrix() []matrixRow {
	const key = "archive-matrix-{p}"
	const create = "archive-create-{p}"
	const legacy = legacyArchivePolicyBase + "/" + key
	const smart = smartArchivePolicyBase + "/" + key
	const enablement = `{"enabled":true}`

	seed := func(family model.ArchiveFamily, criteria string) seeder {
		return func(t *testing.T, f *matrixFixture, principal string) {
			t.Helper()
			p := model.ArchivePolicy{Key: "archive-matrix-" + principal, Family: family, Criteria: []byte(criteria)}
			if err := f.db.Archive().CreatePolicy(t.Context(), p); err != nil {
				t.Fatal(err)
			}
		}
	}
	legacySeed := seed(model.ArchiveRetentionV1, `{"searchCriteriaForm":{}}`)
	smartSeed := seed(model.ArchiveSmartV2, `{"packageTypes":["npm"],"repos":["**"],"includedPackages":["**"]}`)
	return []matrixRow{
		at("GET "+legacyArchivePolicyBase, "", administrators, 200),
		row("GET "+legacyArchivePolicy, legacy, "", administrators, 200).seeding(legacySeed),
		row("POST "+legacyArchivePolicy, legacyArchivePolicyBase+"/"+create, archivePolicyBody(create, legacyArchivePolicyFields), administrators, 201),
		row("PUT "+legacyArchivePolicy, legacy, archivePolicyBody(key, legacyArchivePolicyFields), administrators, 200).seeding(legacySeed),
		row("DELETE "+legacyArchivePolicy, legacy, "", administrators, 200).seeding(legacySeed),
		at("GET "+smartArchivePolicyBase, "", administrators, 200),
		at("GET "+smartArchivePolicyBase+"/view", "", administrators, 200),
		row("GET "+smartArchivePolicy, smart, "", administrators, 200).seeding(smartSeed),
		row("POST "+smartArchivePolicy, smartArchivePolicyBase+"/"+create, archivePolicyBody(create, smartArchivePolicyFields), administrators, 201),
		row("PUT "+smartArchivePolicy, smart, archivePolicyBody(key, smartArchivePolicyFields), administrators, 200).seeding(smartSeed),
		row("DELETE "+smartArchivePolicy, smart, "", administrators, 200).seeding(smartSeed),
		row("POST "+smartArchivePolicy+"/enablement", smart+"/enablement", enablement, administrators, 200).seeding(smartSeed),
	}
}

func archivePolicyBody(key, fields string) string {
	return `{"key":"` + key + `",` + fields + "}"
}

func archivePolicyStatusRows() []statusCase {
	const key = "archive-status"
	const legacy = legacyArchivePolicyBase + "/" + key
	const smart = smartArchivePolicyBase + "/" + key
	const missingLegacy = legacyArchivePolicyBase + "/missing-policy"
	const missingSmart = smartArchivePolicyBase + "/missing-policy"
	const view = smartArchivePolicyBase + "/view"
	const enable = "POST " + smartArchivePolicy + "/enablement"
	const enablement = `{"enabled":true}`

	legacyBody := archivePolicyBody(key, legacyArchivePolicyFields)
	smartBody := archivePolicyBody(key, smartArchivePolicyFields)
	return []statusCase{
		{"POST " + legacyArchivePolicy, legacy, "admin", legacyBody, 201},
		{"POST " + legacyArchivePolicy, legacy, "admin", legacyBody, 409},
		{"POST " + legacyArchivePolicy, legacy, "admin", `{"key":"archive-status","enabled":true}`, 400},
		{"GET " + legacyArchivePolicy, legacy, "admin", "", 200},
		{"GET " + legacyArchivePolicy, legacy, "user", "", 403},
		{"GET " + legacyArchivePolicy, legacy, "", "", 401},
		{"GET " + legacyArchivePolicy, missingLegacy, "admin", "", 404},
		{"GET " + legacyArchivePolicyBase, legacyArchivePolicyBase, "admin", "", 200},
		{"PUT " + legacyArchivePolicy, legacy, "admin", legacyBody, 200},
		{"PUT " + legacyArchivePolicy, missingLegacy, "admin", archivePolicyBody("missing-policy", legacyArchivePolicyFields), 404},
		{"GET " + smartArchivePolicy, smart, "admin", "", 404},
		{"POST " + smartArchivePolicy, smart, "admin", archivePolicyBody(key, `"enabled":true,`+smartArchivePolicyFields), 400},
		{"POST " + smartArchivePolicy, smart, "admin", smartBody, 201},
		{"POST " + smartArchivePolicy, smart, "admin", smartBody, 409},
		{"GET " + smartArchivePolicy, smart, "admin", "", 200},
		{"GET " + smartArchivePolicyBase, smartArchivePolicyBase, "admin", "", 200},
		{"GET " + view, view, "admin", "", 200},
		{"GET " + view, view, "user", "", 403},
		{"GET " + view, view, "", "", 401},
		{enable, smart + "/enablement", "admin", "{}", 400},
		{enable, missingSmart + "/enablement", "admin", enablement, 404},
		{enable, smart + "/enablement", "admin", enablement, 200},
		{"PUT " + smartArchivePolicy, smart, "admin", smartBody, 200},
		{"PUT " + smartArchivePolicy, missingSmart, "admin", archivePolicyBody("missing-policy", smartArchivePolicyFields), 404},
		{"DELETE " + smartArchivePolicy, smart, "admin", "", 200},
		{"DELETE " + smartArchivePolicy, smart, "admin", "", 404},
		{"GET " + legacyArchivePolicy, legacy, "admin", "", 200},
		{"DELETE " + legacyArchivePolicy, legacy, "admin", "", 200},
		{"DELETE " + legacyArchivePolicy, legacy, "admin", "", 404},
	}
}
