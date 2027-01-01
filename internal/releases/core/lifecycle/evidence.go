package lifecycle

import (
	"strconv"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// PromotionPredicateType is the predicate type of the evidence a completed
// promotion leaves.
const PromotionPredicateType = "https://jfrog.com/evidence/promotion/v1"

// promotionPredicate is the captured predicate, its members in JFrog's
// order.
type promotionPredicate struct {
	Timestamp     string          `json:"timestamp"`
	CreatedBy     string          `json:"createdBy"`     //nolint:tagliatelle // JFrog's member name
	ServiceID     string          `json:"serviceId"`     //nolint:tagliatelle // JFrog's member name
	BaseURL       string          `json:"baseUrl"`       //nolint:tagliatelle // JFrog's member name
	OperationType string          `json:"operationType"` //nolint:tagliatelle // JFrog's member name
	Target        promotionTarget `json:"target"`
	Mutable       bool            `json:"mutable"`
}

type promotionTarget struct {
	Environment          string   `json:"environment"`
	IncludedRepositories []string `json:"includedRepositoryKeys"` //nolint:tagliatelle // JFrog's member name
	ExcludedRepositories []string `json:"excludedRepositoryKeys"` //nolint:tagliatelle // JFrog's member name
	PathMappings         []string `json:"pathMappings"`           //nolint:tagliatelle // JFrog's member name
}

// evidenceName is the file name of the evidence of the promotion created
// at created, which no other promotion of its version shares.
func evidenceName(created time.Time) string {
	return "promotion-" + strconv.FormatInt(created.UnixMilli(), 10) + ".json"
}

// operationType is the predicate's name of a promotion's operation: COPY as
// captured, and MOVE [I].
func operationType(operation string) string {
	if operation == model.PromotionMove {
		return "MOVE"
	}
	return "COPY"
}

// evidenceOf is the evidence that rec completed, on the server at baseURL.
func evidenceOf(rec model.Promotion, baseURL string) bundlev2.GeneratedEvidence {
	return bundlev2.GeneratedEvidence{
		Name: evidenceName(rec.Created), PredicateType: PromotionPredicateType,
		Predicate: promotionPredicate{
			Timestamp: httpkit.FormatTime(rec.Created), CreatedBy: rec.CreatedBy, ServiceID: rec.ServiceID, BaseURL: baseURL,
			OperationType: operationType(rec.Operation),
			// Appended to a list that is not nil, so that no key is [] and
			// not null.
			Target: promotionTarget{
				Environment:          rec.Stage,
				IncludedRepositories: append([]string{}, rec.IncludedRepositories...),
				ExcludedRepositories: append([]string{}, rec.ExcludedRepositories...),
				PathMappings:         []string{},
			},
		},
		KeyName: rec.KeyName, Stage: rec.Stage, CreatedBy: rec.CreatedBy, At: rec.Created,
	}
}
