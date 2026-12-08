package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// ActionBeforeBuildInfoSave runs before a published build-info document is
// stored (HOOK-07). Its statuses are the bare PROCEED, STOP and WARN.
const ActionBeforeBuildInfoSave = "BEFORE_BUILD_INFO_SAVE"

// BuildInfoPayload is the input of BEFORE_BUILD_INFO_SAVE and
// AFTER_BUILD_INFO_SAVE: the run alone, with no userContext. JFrog's 7.x
// samples (workers-code-samples.md) and its live catalogue's
// AfterBuildInfoSaveRequest type send only build, so the ticket's
// userContext is not added. Build is absent for an after-action whose run
// was deleted before the worker ran [I].
type BuildInfoPayload struct {
	Build *DetailedBuildRun `json:"build,omitempty"`
}

// DetailedBuildRun is JFrog's DetailedBuildRun, the members its live
// catalogue types (testdata/jfrog-actions/afterBuildInfoSave.json), each
// one sent even when the document lacks it, as a string-typed member
// cannot be undefined there. It is derived from the published document,
// which carries more (vcs, issues, environment properties) that JFrog's
// type does not.
//
//nolint:tagliatelle // the names of JFrog's worker payloads
type DetailedBuildRun struct {
	Name                 string                 `json:"name"`
	Number               string                 `json:"number"`
	Started              string                 `json:"started"`
	BuildAgent           string                 `json:"buildAgent"`
	Agent                string                 `json:"agent"`
	DurationMillis       int64                  `json:"durationMillis"`
	Principal            string                 `json:"principal"`
	ArtifactoryPrincipal string                 `json:"artifactoryPrincipal"`
	URL                  string                 `json:"url"`
	ParentName           string                 `json:"parentName"`
	ParentNumber         string                 `json:"parentNumber"`
	BuildRepo            string                 `json:"buildRepo"`
	Modules              []BuildRunModule       `json:"modules"`
	ReleaseStatus        string                 `json:"releaseStatus"`
	PromotionStatuses    []BuildPromotionStatus `json:"promotionStatuses"`
}

// BuildRunModule is DetailedBuildRun's Module.
type BuildRunModule struct {
	ID           string               `json:"id"`
	Artifacts    []BuildRunArtifact   `json:"artifacts"`
	Dependencies []BuildRunDependency `json:"dependencies"`
}

// BuildRunArtifact is DetailedBuildRun's Artifact.
//
//nolint:tagliatelle // the names of JFrog's worker payloads
type BuildRunArtifact struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	SHA1       string `json:"sha1"`
	SHA256     string `json:"sha256"`
	MD5        string `json:"md5"`
	RemotePath string `json:"remotePath"`
	Properties string `json:"properties"`
}

// BuildRunDependency is DetailedBuildRun's Dependency.
//
//nolint:tagliatelle // the names of JFrog's worker payloads
type BuildRunDependency struct {
	ID          string `json:"id"`
	Scopes      string `json:"scopes"`
	RequestedBy string `json:"requestedBy"`
}

// BuildPromotionStatus is DetailedBuildRun's PromotionStatus.
//
//nolint:tagliatelle // the names of JFrog's worker payloads
type BuildPromotionStatus struct {
	Status     string `json:"status"`
	Comment    string `json:"comment"`
	Repository string `json:"repository"`
	Timestamp  string `json:"timestamp"`
	User       string `json:"user"`
	CIUser     string `json:"ciUser"`
}

// NewDetailedBuildRun derives the DetailedBuildRun of a published
// build-info document stored in buildRepo. JFrog types every member but
// durationMillis as a string, so the derivation of the document's
// structured members is [I]:
//   - buildAgent and agent are "name/version", as JFrog's sample
//     "GENERIC/1.00.0" reads, or the name alone without a version;
//   - an artifact's remotePath is its originalDeploymentRepo and path
//     joined by "/", the path alone without a repository, and a document's
//     own remotePath wins;
//   - an artifact's properties, and a dependency's requestedBy, are their
//     JSON text, empty when absent; a dependency's scopes are joined by ",";
//   - promotionStatuses are the document's statuses, and releaseStatus the
//     last one's status;
//   - buildRepo is the build-info repository that stores the run.
//
// A member of another JSON type than the one read (a number for a string)
// reads as its JSON text, so a document Artifactory accepts is never
// refused here.
func NewDetailedBuildRun(doc []byte, buildRepo string) (DetailedBuildRun, error) {
	var d map[string]json.RawMessage
	if err := json.Unmarshal(doc, &d); err != nil {
		return DetailedBuildRun{}, fmt.Errorf("decode the build-info document: %w", err)
	}
	r := DetailedBuildRun{
		Name: text(d["name"]), Number: text(d["number"]), Started: text(d["started"]),
		BuildAgent: agentText(d["buildAgent"]), Agent: agentText(d["agent"]),
		DurationMillis: integer(d["durationMillis"]), Principal: text(d["principal"]),
		ArtifactoryPrincipal: text(d["artifactoryPrincipal"]), URL: text(d["url"]),
		ParentName: text(d["parentName"]), ParentNumber: text(d["parentNumber"]), BuildRepo: buildRepo,
		Modules: []BuildRunModule{}, PromotionStatuses: []BuildPromotionStatus{},
	}
	for _, m := range objects(d["modules"]) {
		mod := BuildRunModule{ID: text(m["id"]), Artifacts: []BuildRunArtifact{}, Dependencies: []BuildRunDependency{}}
		for _, a := range objects(m["artifacts"]) {
			mod.Artifacts = append(mod.Artifacts, BuildRunArtifact{
				Name: text(a["name"]), Type: text(a["type"]), SHA1: text(a["sha1"]), SHA256: text(a["sha256"]),
				MD5: text(a["md5"]), RemotePath: remotePath(a), Properties: jsonText(a["properties"]),
			})
		}
		for _, dep := range objects(m["dependencies"]) {
			mod.Dependencies = append(mod.Dependencies, BuildRunDependency{
				ID: text(dep["id"]), Scopes: strings.Join(texts(dep["scopes"]), ","), RequestedBy: jsonText(dep["requestedBy"]),
			})
		}
		r.Modules = append(r.Modules, mod)
	}
	for _, s := range objects(d["statuses"]) {
		r.PromotionStatuses = append(r.PromotionStatuses, BuildPromotionStatus{
			Status: text(s["status"]), Comment: text(s["comment"]), Repository: text(s["repository"]),
			Timestamp: text(s["timestamp"]), User: text(s["user"]), CIUser: text(s["ciUser"]),
		})
	}
	if n := len(r.PromotionStatuses); n > 0 {
		r.ReleaseStatus = r.PromotionStatuses[n-1].Status
	}
	return r, nil
}

// isAbsent reports whether raw is missing or null.
func isAbsent(raw json.RawMessage) bool {
	return len(raw) == 0 || IsNull(raw)
}

// text is raw as a string: a JSON string's value, any other value's JSON
// text, empty when absent.
func text(raw json.RawMessage) string {
	if isAbsent(raw) {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(bytes.TrimSpace(raw))
}

// jsonText is raw's compact JSON text, empty when absent or empty.
func jsonText(raw json.RawMessage) string {
	if isAbsent(raw) {
		return ""
	}
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return string(bytes.TrimSpace(raw))
	}
	switch b.String() {
	case "{}", "[]", `""`:
		return ""
	}
	return b.String()
}

// integer is raw as a whole number, 0 when it is not one.
func integer(raw json.RawMessage) int64 {
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return 0
		}
		n = json.Number(s)
	}
	if v, err := n.Int64(); err == nil {
		return v
	}
	if f, err := n.Float64(); err == nil {
		return int64(f)
	}
	return 0
}

// texts is a JSON array's members as text; a single value is a list of
// one.
func texts(raw json.RawMessage) []string {
	if isAbsent(raw) {
		return nil
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return []string{text(raw)}
	}
	out := make([]string, 0, len(list))
	for _, v := range list {
		out = append(out, text(v))
	}
	return out
}

// objects is a JSON array's object members; other members, and a value
// that is not an array, are skipped.
func objects(raw json.RawMessage) []map[string]json.RawMessage {
	var list []json.RawMessage
	if isAbsent(raw) || json.Unmarshal(raw, &list) != nil {
		return nil
	}
	out := make([]map[string]json.RawMessage, 0, len(list))
	for _, v := range list {
		var m map[string]json.RawMessage
		if json.Unmarshal(v, &m) == nil && m != nil {
			out = append(out, m)
		}
	}
	return out
}

// agentText is a build-info agent, {name, version}, as "name/version".
func agentText(raw json.RawMessage) string {
	var a struct {
		Name    json.RawMessage `json:"name"`
		Version json.RawMessage `json:"version"`
	}
	if isAbsent(raw) {
		return ""
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return text(raw)
	}
	name, version := text(a.Name), text(a.Version)
	if version == "" {
		return name
	}
	return name + "/" + version
}

// remotePath is where an artifact was deployed: see NewDetailedBuildRun.
func remotePath(a map[string]json.RawMessage) string {
	if p := text(a["remotePath"]); p != "" {
		return p
	}
	repoKey, p := text(a["originalDeploymentRepo"]), strings.TrimPrefix(text(a["path"]), "/")
	if repoKey == "" || p == "" {
		return p
	}
	return repoKey + "/" + p
}

// BuildDocuments reads a stored run's build-info document for another
// module, without a caller's permission: the workers module reads it when
// an AFTER_BUILD_INFO_SAVE worker runs (HOOK-07), as the workers it runs
// were saved by an administrator. kernel.ErrNotFound when the run is gone.
type BuildDocuments interface {
	// Document returns the document of the run projectKey ("" for the
	// default project), name, number and started identify, and the
	// build-info repository that stores it.
	Document(ctx context.Context, projectKey, name, number string, started time.Time) (doc []byte, buildRepo string, err error)
}
