package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// TestFailure is a test delivery the receiver did not accept, or one that
// could not be sent. Reason names the receiver's status or a safe error
// class, never the URL or a secret; the wording is artifactweave's [I].
type TestFailure struct{ Reason string }

func (e *TestFailure) Error() string { return "test delivery failed: " + e.Reason }

// samples are the dummy data objects a test sends for each delivered
// domain: the documented field names [D] with values of artifactweave's
// own [I]. Domains without a producer send an empty object [I].
var samples = map[model.WebhookDomain]any{
	model.DomainArtifact: artifactData{
		RepoKey: "example-repo-local", Path: "example/file.txt", Name: "file.txt",
		SHA256: "0000000000000000000000000000000000000000000000000000000000000000",
	},
	model.DomainArtifactProperty: propertyData{
		RepoKey: "example-repo-local", Path: "example/file.txt", Name: "file.txt",
		SHA256: "0000000000000000000000000000000000000000000000000000000000000000", PropertyKey: "example",
		PropertyValues: []string{"value"},
	},
	model.DomainDocker: dockerData{
		RepoKey: "example-docker-local", Path: "example-image/1.0.0/manifest.json", Name: "manifest.json",
		SHA256: "0000000000000000000000000000000000000000000000000000000000000000", ImageName: "example-image",
		Tag: "1.0.0", Platforms: []platformData{{Architecture: "amd64", OS: "linux"}}, ImageType: "docker",
	},
	model.DomainBuild: buildData{
		BuildName: "example-build", BuildNumber: "1", BuildStarted: time.Unix(0, 0).UTC().Format(buildStarted),
		BuildRepo: "artifactory-build-info",
	},
	model.DomainUser: userData{
		Email: "user@example.com", Groups: []string{"readers"}, ProfileUpdatable: true, Realm: "internal",
		Status: "locked", Username: "example-user",
	},
	model.DomainReleaseBundle: bundleData{Name: "example-bundle", Version: "1.0.0"},
	model.DomainDistribution: distributionData{
		Name: "example-bundle", Version: "1.0.0", Edges: []edgeNode{}, StatusMessage: "In queue",
	},
	model.DomainArtifactoryReleaseBundle: destinationData{
		Name: "example-bundle", Version: "1.0.0", StatusMessage: "Release bundle received!",
	},
	model.DomainDestination: destinationData{
		Name: "example-bundle", Version: "1.0.0", StatusMessage: "Release bundle received!",
	},
	model.DomainReleaseBundleV2: bundleV2Data{
		RepositoryKey: "release-bundles-v2", Name: "example-bundle", Version: "1.0.0",
		Created: time.Unix(0, 0).UTC().Format(bundleV2Created), CreatedBy: "example-user", ProjectKey: noProject,
	},
	model.DomainReleaseBundleV2Promotion: promotionData{
		RepositoryKey: "release-bundles-v2", Name: "example-bundle", Version: "1.0.0", Environment: "DEV",
		Created: time.Unix(0, 0).UTC().Format(bundleV2Created), CreatedBy: "example-user", ProjectKey: noProject,
	},
}

// Sample is the dummy event a test sends for subscription w: the sample
// data of its domain and first event type, caused by actor.
func Sample(w model.WebhookSubscription, actor outbox.Actor) Facts {
	data := json.RawMessage(`{}`)
	if v, ok := samples[w.Domain]; ok {
		data = encode(v)
	}
	f := Facts{Domain: w.Domain, Data: data, Actor: actor}
	if len(w.EventTypes) > 0 {
		f.EventType = w.EventTypes[0]
	}
	return f
}

// Test sends one try of the sample event through w's handler: the real
// renderer, signer and transport, with no retry and no record (owner
// decision 6). It returns nil when the receiver answered 2xx.
func (s *Service) Test(ctx context.Context, w model.WebhookSubscription, actor outbox.Actor) error {
	origin, err := s.Origin(ctx)
	if err != nil {
		return fmt.Errorf("webhook origin: %w", err)
	}
	req, err := origin.Build(w, Sample(w, actor))
	if err != nil {
		return &TestFailure{Reason: safeText(err)}
	}
	res, err := s.Transport.Send(ctx, req)
	switch {
	case err != nil:
		return &TestFailure{Reason: safeText(err)}
	case res.Status < http.StatusOK || res.Status >= http.StatusMultipleChoices:
		return &TestFailure{Reason: fmt.Sprintf("the receiver answered %d", res.Status)}
	}
	return nil
}
