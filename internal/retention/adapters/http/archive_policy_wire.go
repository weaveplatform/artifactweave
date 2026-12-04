package retentionhttp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// Raw values preserve extension fields nested inside known criteria as well
// as top-level additions. Execution and configuration fields are projected
// separately from their authoritative columns.
type archivePolicyDocument map[string]json.RawMessage

func archiveDocument(raw []byte, fallback any) (archivePolicyDocument, error) {
	if len(raw) == 0 {
		var err error
		raw, err = json.Marshal(fallback)
		if err != nil {
			return nil, fmt.Errorf("encode archive policy: %w", err)
		}
	}
	var doc archivePolicyDocument
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return nil, fmt.Errorf("expected a JSON object: %w", kernel.ErrInvalid)
	}
	return doc, nil
}

func (d archivePolicyDocument) present(field string) bool {
	value := bytes.TrimSpace(d[field])
	return len(value) != 0 && !bytes.Equal(value, []byte("null"))
}

func (d archivePolicyDocument) move(fields ...string) archivePolicyDocument {
	out := make(archivePolicyDocument, len(fields))
	for _, field := range fields {
		if value, ok := d[field]; ok {
			out[field] = value
			delete(d, field)
		}
	}
	return out
}

func (d archivePolicyDocument) extensions() ([]byte, error) {
	d.move("key", "enabled", "description", "cronExp", "durationInMinutes",
		"expirationTimeInMonths", "skipTrashcan", "projectKey", "lastRunStatus", "nextExecutionTime")
	if len(d) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return nil, fmt.Errorf("encode archive policy extensions: %w", err)
	}
	return raw, nil
}

func legacyArchiveInput(body artgen.ArchivePolicyRequest, raw []byte) (model.ArchivePolicy, error) {
	doc, err := archiveDocument(raw, body)
	if err != nil {
		return model.ArchivePolicy{}, err
	}
	if !doc.present("enabled") {
		return model.ArchivePolicy{}, fmt.Errorf("enabled is required: %w", kernel.ErrInvalid)
	}
	criteria := doc.move("packageRetention", "aqlQuery", "searchCriteriaForm", "packageSearchCriteriaForm")
	for field := range criteria {
		if !criteria.present(field) {
			delete(criteria, field)
		}
	}
	aql := criteria.present("aqlQuery")
	form := criteria.present("searchCriteriaForm")
	packages := criteria.present("packageSearchCriteriaForm")
	if httpkit.Deref(body.PackageRetention) {
		if !packages || aql || form {
			return model.ArchivePolicy{}, fmt.Errorf("package retention requires only packageSearchCriteriaForm: %w", kernel.ErrInvalid)
		}
	} else if packages || aql == form || (aql && strings.TrimSpace(httpkit.Deref(body.AqlQuery)) == "") {
		return model.ArchivePolicy{}, fmt.Errorf("artifact retention requires either aqlQuery or searchCriteriaForm: %w", kernel.ErrInvalid)
	}
	selection, err := json.Marshal(criteria)
	if err != nil {
		return model.ArchivePolicy{}, fmt.Errorf("encode legacy archive criteria: %w", err)
	}
	extensions, err := doc.extensions()
	if err != nil {
		return model.ArchivePolicy{}, err
	}
	return model.ArchivePolicy{
		Key: body.Key, Family: model.ArchiveRetentionV1, Enabled: body.Enabled,
		CronExp: body.CronExp, Description: httpkit.Deref(body.Description),
		DurationMinutes: int(httpkit.Deref(body.DurationInMinutes)), ExpirationMonths: int(httpkit.Deref(body.ExpirationTimeInMonths)),
		SkipTrashcan: httpkit.Deref(body.SkipTrashcan), Criteria: selection, Extensions: extensions,
	}, nil
}

func smartArchiveInput(body artgen.SmartArchivingPolicy, raw []byte) (model.ArchivePolicy, error) {
	doc, err := archiveDocument(raw, body)
	if err != nil {
		return model.ArchivePolicy{}, err
	}
	criteria := body.SearchCriteria
	if !doc.present("searchCriteria") || len(criteria.PackageTypes) == 0 || len(criteria.Repos) == 0 ||
		len(criteria.IncludedPackages) != 1 || strings.TrimSpace(criteria.IncludedPackages[0]) == "" {
		return model.ArchivePolicy{}, fmt.Errorf("searchCriteria requires packageTypes, repos and exactly one included package: %w", kernel.ErrInvalid)
	}
	if httpkit.Deref(body.ProjectKey) != "" &&
		(httpkit.Deref(criteria.IncludeAllProjects) || len(httpkit.Deref(criteria.IncludedProjects)) > 0) {
		return model.ArchivePolicy{}, fmt.Errorf("only global policies can select projects: %w", kernel.ErrInvalid)
	}
	selection := doc["searchCriteria"]
	delete(doc, "searchCriteria")
	extensions, err := doc.extensions()
	if err != nil {
		return model.ArchivePolicy{}, err
	}
	return model.ArchivePolicy{
		Key: body.Key, Family: model.ArchiveSmartV2, Enabled: httpkit.Deref(body.Enabled),
		ProjectKey: httpkit.Deref(body.ProjectKey), CronExp: httpkit.Deref(body.CronExp),
		Description: httpkit.Deref(body.Description), DurationMinutes: httpkit.Deref(body.DurationInMinutes),
		SkipTrashcan: httpkit.Deref(body.SkipTrashcan), Criteria: selection, Extensions: extensions,
	}, nil
}

// storedArchiveDocument reads an optional JSON object kept by the store.
func storedArchiveDocument(raw []byte) (archivePolicyDocument, error) {
	if len(raw) == 0 {
		return archivePolicyDocument{}, nil
	}
	doc, err := archiveDocument(raw, nil)
	if err != nil {
		return nil, fmt.Errorf("decode stored archive policy document: %w", kernel.ErrStore)
	}
	return doc, nil
}

func archiveConfigWire(p model.ArchivePolicy) (map[string]any, error) {
	extensions, err := storedArchiveDocument(p.Extensions)
	if err != nil {
		return nil, err
	}
	out := make(map[string]any, len(extensions)+9)
	for field, value := range extensions {
		out[field] = value
	}
	out["key"] = p.Key
	out["enabled"] = p.Enabled
	out["skipTrashcan"] = p.SkipTrashcan
	if p.Description != "" {
		out["description"] = p.Description
	}
	if p.CronExp != "" {
		out["cronExp"] = p.CronExp
	}
	if p.DurationMinutes != 0 {
		out["durationInMinutes"] = p.DurationMinutes
	}
	return out, nil
}

func smartArchiveWire(p model.ArchivePolicy) (map[string]any, error) {
	out, err := archiveConfigWire(p)
	if err != nil {
		return nil, err
	}
	if p.ProjectKey != "" {
		out["projectKey"] = p.ProjectKey
	}
	criteria, err := storedArchiveDocument(p.Criteria)
	if err != nil {
		return nil, err
	}
	out["searchCriteria"] = criteria
	return out, nil
}

func legacyArchiveWire(p model.ArchivePolicy, lastRun *model.ArchiveExecution, nextExecution *int64) (map[string]any, error) {
	out, err := archiveConfigWire(p)
	if err != nil {
		return nil, err
	}
	if p.ExpirationMonths != 0 {
		out["expirationTimeInMonths"] = p.ExpirationMonths
	}
	criteria, err := storedArchiveDocument(p.Criteria)
	if err != nil {
		return nil, err
	}
	selection := criteria.move("packageRetention", "aqlQuery", "searchCriteriaForm", "packageSearchCriteriaForm")
	if len(selection) == 0 && len(criteria) != 0 {
		// Baseline stores also accepted a bare artifact form.
		out["searchCriteriaForm"] = criteria
	}
	for field, value := range selection {
		out[field] = value
	}
	if nextExecution != nil {
		out["nextExecutionTime"] = *nextExecution
	}
	if lastRun != nil {
		out["lastRunStatus"] = legacyArchiveRunWire(*lastRun)
	}
	return out, nil
}

func legacyArchiveRunWire(e model.ArchiveExecution) map[string]any {
	out := map[string]any{
		"migrationIdentifier": fmt.Sprint(e.ID), "policyName": e.PolicyKey, "state": e.State,
		"triggeredBy": e.TriggeredBy, "progressPercentage": e.Progress(),
		"totalNumberOfArtifacts": e.Total, "completedNumberOfArtifacts": e.Completed,
		"failedNumberOfArtifacts": e.Failed, "totalByteSize": e.TotalBytes,
		"successByteSize": e.SuccessBytes, "failureByteSize": e.FailureBytes,
	}
	if !e.Started.IsZero() {
		out["startTime"] = e.Started.UnixMilli()
	}
	if !e.Finished.IsZero() {
		out["finishTime"] = e.Finished.UnixMilli()
	}
	return out
}
