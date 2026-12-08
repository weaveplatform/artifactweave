package notifications_test

import (
	"errors"
	"strings"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
)

// TestUnitRepositoryTopicsHaveNoWebhookDomain: the repository topics
// (HOOK-06) name no webhook domain, as JFrog has none for repositories,
// so no subscription can select them and notifications delivers nothing
// for them; the workers' AFTER_REPO_* actions are their only consumer.
func TestUnitRepositoryTopicsHaveNoWebhookDomain(t *testing.T) {
	for _, topic := range []string{
		artifactsapi.RepositoryCreated, artifactsapi.RepositoryUpdated, artifactsapi.RepositoryDeleted,
	} {
		domain, event, _ := strings.Cut(topic, ".")
		for _, d := range []string{domain, "repositories", "repo"} {
			if err := model.ValidateEventTypes(model.WebhookDomain(d), []string{event}); !errors.Is(err, model.ErrInvalidEventType) {
				t.Errorf("%s: the %s domain accepts %s: %v", topic, d, event, err)
			}
		}
	}
}
