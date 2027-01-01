package delivery

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	relapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// Facts is what one event delivers and what a subscription's criteria
// match it on. Data is the documented data object, encoded once in the
// documentation's field order, so every receiver of the event is sent the
// same bytes. The matching fields never reach a receiver.
type Facts struct {
	Domain    model.WebhookDomain `json:"domain"`
	EventType string              `json:"event_type"`
	Data      json.RawMessage     `json:"data"`
	// RepoKey and Path are the repository and path the artifact criteria
	// match: the source's for a move, copy or promotion, as the event types
	// page says the webhook applies to the repositories it leaves [D].
	RepoKey string `json:"repo_key,omitempty"`
	Path    string `json:"path,omitempty"`
	// RepoClass is the repository's class when the event was consumed; empty
	// once the repository is gone, when only repoKeys can select it [I].
	RepoClass  string `json:"repo_class,omitempty"`
	ProjectKey string `json:"project_key,omitempty"`
	BuildName  string `json:"build_name,omitempty"`
	BundleName string `json:"bundle_name,omitempty"`
	// BundleRepository is a release bundle v2's storing repository, and
	// Stage the stage it was promoted to.
	BundleRepository string       `json:"bundle_repository,omitempty"`
	Stage            string       `json:"stage,omitempty"`
	Actor            outbox.Actor `json:"actor"`
	// ActorUser, set for the user domain, names the locked user, whose
	// identity the documented sample's userContext shows [I].
	ActorUser string    `json:"actor_user,omitempty"`
	At        time.Time `json:"at"`
}

// decoder turns one producer payload into Facts; ok is false for an event
// that delivers nothing, such as a folder's creation.
type decoder func(topic string, payload []byte) (f Facts, ok bool, err error)

// topic maps one module event topic to its webhook domain and event type.
type topic struct {
	domain    model.WebhookDomain
	eventType string
	decode    decoder
}

// topics are every module topic a webhook domain is delivered from. The
// repository topics have no webhook domain; artifact_lifecycle (P28),
// AppTrust (P25), Xray (P26) and Curation (P27) have no producer.
// TestUnitEveryTopicDeliversAnAcceptedPair fails when a topic here delivers
// a pair the model does not accept.
var topics = map[string]topic{
	artapi.ArtifactDeployed: {model.DomainArtifact, "deployed", artifactFacts},
	artapi.ArtifactDeleted:  {model.DomainArtifact, "deleted", artifactFacts},
	artapi.ArtifactMoved:    {model.DomainArtifact, "moved", artifactFacts},
	artapi.ArtifactCopied:   {model.DomainArtifact, "copied", artifactFacts},
	artapi.ArtifactCached:   {model.DomainArtifact, "cached", artifactFacts},
	artapi.PropertyAdded:    {model.DomainArtifactProperty, "added", propertyFacts},
	artapi.PropertyDeleted:  {model.DomainArtifactProperty, "deleted", propertyFacts},
	artapi.DockerPushed:     {model.DomainDocker, "pushed", dockerFacts},
	artapi.DockerDeleted:    {model.DomainDocker, "deleted", dockerFacts},
	artapi.DockerPromoted:   {model.DomainDocker, "promoted", dockerFacts},
	artapi.BuildUploaded:    {model.DomainBuild, "uploaded", buildFacts},
	artapi.BuildDeleted:     {model.DomainBuild, "deleted", buildFacts},
	artapi.BuildPromoted:    {model.DomainBuild, "promoted", buildFacts},
	accessapi.UserLocked:    {model.DomainUser, "locked", userFacts},

	relapi.ReleaseBundleCreated: {model.DomainReleaseBundle, "created", bundleFacts},
	relapi.ReleaseBundleSigned:  {model.DomainReleaseBundle, "signed", bundleFacts},
	relapi.ReleaseBundleDeleted: {model.DomainReleaseBundle, "deleted", bundleFacts},

	relapi.DistributionDistributeStarted:   {model.DomainDistribution, "distribute_started", distributionFacts},
	relapi.DistributionDistributeCompleted: {model.DomainDistribution, "distribute_completed", distributionFacts},
	relapi.DistributionDistributeAborted:   {model.DomainDistribution, "distribute_aborted", distributionFacts},
	relapi.DistributionDistributeFailed:    {model.DomainDistribution, "distribute_failed", distributionFacts},
	relapi.DistributionDeleteStarted:       {model.DomainDistribution, "delete_started", distributionFacts},
	relapi.DistributionDeleteCompleted:     {model.DomainDistribution, "delete_completed", distributionFacts},
	relapi.DistributionDeleteFailed:        {model.DomainDistribution, "delete_failed", distributionFacts},

	relapi.ArtifactoryBundleReceived:        {model.DomainArtifactoryReleaseBundle, "received", edgeBundleFacts},
	relapi.ArtifactoryBundleDeleteStarted:   {model.DomainArtifactoryReleaseBundle, "delete_started", edgeBundleFacts},
	relapi.ArtifactoryBundleDeleteCompleted: {model.DomainArtifactoryReleaseBundle, "delete_completed", edgeBundleFacts},
	relapi.ArtifactoryBundleDeleteFailed:    {model.DomainArtifactoryReleaseBundle, "delete_failed", edgeBundleFacts},

	relapi.DestinationReceived:        {model.DomainDestination, "received", destinationFacts},
	relapi.DestinationDeleteStarted:   {model.DomainDestination, "delete_started", destinationFacts},
	relapi.DestinationDeleteCompleted: {model.DomainDestination, "delete_completed", destinationFacts},
	relapi.DestinationDeleteFailed:    {model.DomainDestination, "delete_failed", destinationFacts},

	relapi.ReleaseBundleV2Started:   {model.DomainReleaseBundleV2, "release_bundle_v2_started", bundleV2Facts},
	relapi.ReleaseBundleV2Completed: {model.DomainReleaseBundleV2, "release_bundle_v2_completed", bundleV2Facts},
	relapi.ReleaseBundleV2Failed:    {model.DomainReleaseBundleV2, "release_bundle_v2_failed", bundleV2Facts},

	relapi.ReleaseBundleV2PromotionStarted:   {model.DomainReleaseBundleV2Promotion, "release_bundle_v2_promotion_started", bundleV2Facts},
	relapi.ReleaseBundleV2PromotionCompleted: {model.DomainReleaseBundleV2Promotion, "release_bundle_v2_promotion_completed", bundleV2Facts},
	relapi.ReleaseBundleV2PromotionFailed:    {model.DomainReleaseBundleV2Promotion, "release_bundle_v2_promotion_failed", bundleV2Facts},
}

// Topics lists every module topic webhooks are delivered from.
func Topics() []string {
	out := make([]string, 0, len(topics))
	for name := range topics {
		out = append(out, name)
	}
	return out
}

// FactsOf decodes one committed module event. ok is false for a topic no
// webhook domain delivers, or an event that delivers nothing.
func FactsOf(name string, payload []byte, at time.Time) (Facts, bool, error) {
	t, known := topics[name]
	if !known {
		return Facts{}, false, nil
	}
	f, ok, err := t.decode(name, payload)
	if err != nil || !ok {
		return Facts{}, false, err
	}
	f.Domain, f.EventType, f.At = t.domain, t.eventType, at.UTC()
	return f, true, nil
}

func decode(topicName string, payload []byte, into any) error {
	if err := json.Unmarshal(payload, into); err != nil {
		return fmt.Errorf("decode %s event: %w", topicName, err)
	}
	return nil
}

func encode(v any) json.RawMessage {
	// Every data type is a struct of strings, numbers, booleans and lists
	// of them, which encoding/json always encodes.
	raw, _ := json.Marshal(v)
	return raw
}

// artifactData is the artifact domain's data object [D].
type artifactData struct {
	RepoKey        string `json:"repo_key"`
	Path           string `json:"path"`
	Name           string `json:"name"`
	SHA256         string `json:"sha256"`
	Size           int64  `json:"size"`
	SourceRepoPath string `json:"source_repo_path,omitempty"`
	TargetRepoPath string `json:"target_repo_path,omitempty"`
}

// artifactFacts delivers a file's deploy, delete, move, copy or cache fill.
// Folders and raw cache representations deliver nothing [I]: the event
// types page names artifacts only. A move or copy is described, and
// matched, by its source item, with source_repo_path and target_repo_path
// the two repository keys, as the documented sample shows them [D] [I].
func artifactFacts(name string, payload []byte) (Facts, bool, error) {
	var e artapi.ArtifactEvent
	if err := decode(name, payload, &e); err != nil {
		return Facts{}, false, err
	}
	if e.Item.Folder || e.Item.Variant != "" || e.Item.Repository.Key == "" {
		return Facts{}, false, nil
	}
	item := e.Item
	data := artifactData{SHA256: e.SHA256, Size: e.Size}
	if e.Source != nil && (name == artapi.ArtifactMoved || name == artapi.ArtifactCopied) {
		item = *e.Source
		data.SourceRepoPath, data.TargetRepoPath = e.Source.Repository.Key, e.Item.Repository.Key
	}
	data.RepoKey, data.Path, data.Name = item.Repository.Key, item.Path, path.Base(item.Path)
	return Facts{
		Data: encode(data), RepoKey: item.Repository.Key, Path: item.Path,
		ProjectKey: item.Repository.ProjectKey, Actor: e.Actor,
	}, true, nil
}

// propertyData is the artifact_property domain's data object [D].
type propertyData struct {
	RepoKey        string   `json:"repo_key"`
	Path           string   `json:"path"`
	Name           string   `json:"name"`
	SHA256         string   `json:"sha256"`
	Size           int64    `json:"size"`
	PropertyKey    string   `json:"property_key"`
	PropertyValues []string `json:"property_values"`
}

// propertyFacts delivers one key's transition on a file, a folder or a
// repository's root, as the event types page lists them [D].
func propertyFacts(name string, payload []byte) (Facts, bool, error) {
	var e artapi.PropertyEvent
	if err := decode(name, payload, &e); err != nil {
		return Facts{}, false, err
	}
	if e.Item.Repository.Key == "" || e.Item.Variant != "" {
		return Facts{}, false, nil
	}
	values := e.Values
	if values == nil {
		values = []string{}
	}
	data := propertyData{
		RepoKey: e.Item.Repository.Key, Path: e.Item.Path, Name: path.Base(e.Item.Path), SHA256: e.SHA256,
		Size: e.Size, PropertyKey: e.Property, PropertyValues: values,
	}
	if e.Item.Path == "" || e.Item.Path == "." {
		data.Path, data.Name = "", ""
	}
	return Facts{
		Data: encode(data), RepoKey: e.Item.Repository.Key, Path: e.Item.Path,
		ProjectKey: e.Item.Repository.ProjectKey, Actor: e.Actor,
	}, true, nil
}

// platformData is one entry of the docker domain's platforms [D].
type platformData struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
}

// dockerData is the docker domain's data object [D].
type dockerData struct {
	RepoKey    string         `json:"repo_key"`
	Path       string         `json:"path"`
	Name       string         `json:"name"`
	SHA256     string         `json:"sha256"`
	Size       int64          `json:"size"`
	ImageName  string         `json:"image_name"`
	Tag        string         `json:"tag"`
	Platforms  []platformData `json:"platforms"`
	ImageType  string         `json:"image_type"`
	TargetRepo string         `json:"target_repo,omitempty"`
	TargetTag  string         `json:"target_tag,omitempty"`
}

// dockerFacts delivers a tag's push, deletion or promotion. A promotion is
// described, and matched, by its source tag, with target_repo and
// target_tag where it landed [D].
func dockerFacts(name string, payload []byte) (Facts, bool, error) {
	var e artapi.DockerEvent
	if err := decode(name, payload, &e); err != nil {
		return Facts{}, false, err
	}
	image := e.Image
	var target *artapi.EventImage
	if name == artapi.DockerPromoted && e.Source != nil {
		image, target = *e.Source, &e.Image
	}
	if image.Repository.Key == "" {
		return Facts{}, false, nil
	}
	data := dockerData{
		RepoKey: image.Repository.Key, Path: image.Manifest, Name: path.Base(image.Manifest),
		// The digest names the manifest by its SHA-256, which the payload
		// states as bare hex like every other domain's sha256.
		SHA256: strings.TrimPrefix(image.Digest, "sha256:"), Size: image.Size, ImageName: image.Name, Tag: image.Tag,
		Platforms: []platformData{}, ImageType: image.ImageType,
	}
	if image.Manifest == "" {
		data.Name = ""
	}
	for _, p := range image.Platforms {
		data.Platforms = append(data.Platforms, platformData(p))
	}
	if target != nil {
		data.TargetRepo, data.TargetTag = target.Repository.Key, target.Tag
	}
	return Facts{
		Data: encode(data), RepoKey: image.Repository.Key, Path: image.Manifest,
		ProjectKey: image.Repository.ProjectKey, Actor: e.Actor,
	}, true, nil
}

// buildStarted is the documented build_started layout [D].
const buildStarted = "2006-01-02T15:04:05.000-0700"

// buildData is the build domain's data object [D].
type buildData struct {
	BuildName    string `json:"build_name"`
	BuildNumber  string `json:"build_number"`
	BuildStarted string `json:"build_started"`
	BuildRepo    string `json:"build_repo"`
}

// buildFacts delivers a run's publication, deletion or promotion. A run's
// build_repo is its project's <project>-build-info repository, or
// artifactory-build-info outside a project.
func buildFacts(name string, payload []byte) (Facts, bool, error) {
	var e artapi.BuildEvent
	if err := decode(name, payload, &e); err != nil {
		return Facts{}, false, err
	}
	repoKey := "artifactory-build-info"
	if e.Build.ProjectKey != "" {
		repoKey = e.Build.ProjectKey + "-build-info"
	}
	data := buildData{
		BuildName: e.Build.Name, BuildNumber: e.Build.Number,
		BuildStarted: e.Build.Started.UTC().Format(buildStarted), BuildRepo: repoKey,
	}
	return Facts{Data: encode(data), ProjectKey: e.Build.ProjectKey, BuildName: e.Build.Name, Actor: e.Actor}, true, nil
}

// userData is the user domain's data object [D].
type userData struct {
	Admin                    bool     `json:"admin"`
	DisableUIAccess          bool     `json:"disable_ui_access"`
	Email                    string   `json:"email"`
	Groups                   []string `json:"groups"`
	InternalPasswordDisabled bool     `json:"internal_password_disabled"`
	LastLoggedIn             string   `json:"last_logged_in"`
	ProfileUpdatable         bool     `json:"profile_updatable"`
	Realm                    string   `json:"realm"`
	Status                   string   `json:"status"`
	Username                 string   `json:"username"`
}

// userFacts delivers an account lock. A user who never logged in has an
// empty last_logged_in [I].
func userFacts(name string, payload []byte) (Facts, bool, error) {
	var e accessapi.UserLockedEvent
	if err := decode(name, payload, &e); err != nil {
		return Facts{}, false, err
	}
	data := userData{Username: e.User, Groups: []string{}, Status: "locked"}
	realm := ""
	if a := e.Account; a != nil {
		data.Admin, data.DisableUIAccess, data.Email = a.Admin, a.DisableUIAccess, a.Email
		data.InternalPasswordDisabled, data.ProfileUpdatable = a.InternalPasswordDisabled, a.ProfileUpdatable
		data.Realm, data.Status, realm = a.Realm, a.Status, a.Realm
		if len(a.Groups) > 0 {
			data.Groups = a.Groups
		}
		if !a.LastLoggedIn.IsZero() {
			data.LastLoggedIn = a.LastLoggedIn.UTC().Format(time.RFC3339)
		}
	}
	actor := outbox.Actor{Name: e.User, Realm: realm}
	return Facts{Data: encode(data), Actor: actor, ActorUser: e.User}, true, nil
}

// bundleData is the release_bundle domain's data object [D]. A version's
// size is not recorded with its event, so release_bundle_size is 0 [I].
type bundleData struct {
	Name    string `json:"release_bundle_name"`
	Version string `json:"release_bundle_version"`
	Size    int64  `json:"release_bundle_size"`
}

func bundleFacts(name string, payload []byte) (Facts, bool, error) {
	var e relapi.BundleEvent
	if err := decode(name, payload, &e); err != nil {
		return Facts{}, false, err
	}
	data := bundleData{Name: e.Bundle.Name, Version: e.Bundle.Version}
	return Facts{Data: encode(data), ProjectKey: e.Bundle.ProjectKey, BundleName: e.Bundle.Name, Actor: e.Actor}, true, nil
}

// edgeNode is one entry of the distribution domain's edge_node_info_list
// [D]; an edge's address is not recorded with the event, so it is its
// service id [I].
type edgeNode struct {
	Name    string `json:"edge_node_name"`
	Address string `json:"edge_node_address"`
}

// distributionData is the distribution domain's data object [D].
type distributionData struct {
	Name          string     `json:"release_bundle_name"`
	Version       string     `json:"release_bundle_version"`
	Size          int64      `json:"release_bundle_size"`
	Edges         []edgeNode `json:"edge_node_info_list"`
	StatusMessage string     `json:"status_message"`
	TransactionID int64      `json:"transaction_id"`
}

// distributionFacts delivers a tracker's start or end; status_message is
// the tracker's status [I].
func distributionFacts(name string, payload []byte) (Facts, bool, error) {
	var e relapi.DistributionEvent
	if err := decode(name, payload, &e); err != nil {
		return Facts{}, false, err
	}
	data := distributionData{
		Name: e.Bundle.Name, Version: e.Bundle.Version, Edges: []edgeNode{},
		StatusMessage: e.Status, TransactionID: e.TrackerID,
	}
	for _, site := range e.Sites {
		data.Edges = append(data.Edges, edgeNode{Name: site.Name, Address: site.ServiceID})
	}
	return Facts{Data: encode(data), ProjectKey: e.Bundle.ProjectKey, BundleName: e.Bundle.Name, Actor: e.Actor}, true, nil
}

// destinationData is the destination domain's data object [D], which the
// artifactory_release_bundle domain shares [I]: the event types page does
// not document that domain's payload.
type destinationData struct {
	Name          string `json:"release_bundle_name"`
	Version       string `json:"release_bundle_version"`
	StatusMessage string `json:"status_message"`
}

// destinationStatus is the status_message of a destination event: the
// documented message on receipt [D], a failed job's error, or the
// transition's name [I].
func destinationStatus(name, failure string) string {
	switch {
	case failure != "":
		return failure
	case name == relapi.DestinationReceived || name == relapi.ArtifactoryBundleReceived:
		return "Release bundle received!"
	case name == relapi.DestinationDeleteStarted || name == relapi.ArtifactoryBundleDeleteStarted:
		return "Release bundle deletion started"
	case name == relapi.DestinationDeleteFailed || name == relapi.ArtifactoryBundleDeleteFailed:
		return "Release bundle deletion failed"
	default:
		return "Release bundle deleted"
	}
}

func destinationFacts(name string, payload []byte) (Facts, bool, error) {
	var e relapi.DestinationEvent
	if err := decode(name, payload, &e); err != nil {
		return Facts{}, false, err
	}
	data := destinationData{Name: e.Bundle.Name, Version: e.Bundle.Version, StatusMessage: destinationStatus(name, e.Error)}
	return Facts{Data: encode(data), ProjectKey: e.Bundle.ProjectKey, BundleName: e.Bundle.Name, Actor: e.Actor}, true, nil
}

func edgeBundleFacts(name string, payload []byte) (Facts, bool, error) {
	var e relapi.ArtifactoryBundleEvent
	if err := decode(name, payload, &e); err != nil {
		return Facts{}, false, err
	}
	data := destinationData{Name: e.Bundle.Name, Version: e.Bundle.Version, StatusMessage: destinationStatus(name, e.Error)}
	return Facts{Data: encode(data), ProjectKey: e.Bundle.ProjectKey, BundleName: e.Bundle.Name, Actor: e.Actor}, true, nil
}

// bundleV2Created is the layout of a v2 event's created, in UTC: the one
// the Lifecycle API answers with, as captured.
const bundleV2Created = "2006-01-02T15:04:05.000Z"

// noProject is the project_key of a v2 event of no project, as captured.
const noProject = "default"

// bundleV2Data is the release_bundle_v2 domain's data object, as captured:
// the documented members, and then the ones the page leaves out. Message
// is in a failed event alone.
type bundleV2Data struct {
	RepositoryKey string `json:"repository_key"`
	Name          string `json:"release_bundle_name"`
	Version       string `json:"release_bundle_version"`
	Created       string `json:"created"`
	CreatedBy     string `json:"created_by"`
	ProjectKey    string `json:"project_key"`
	Draft         bool   `json:"draft"`
	Message       string `json:"message,omitempty"`
}

// promotionData is the release_bundle_v2_promotion domain's data object, as
// bundleV2Data is the other's. CreatedMillis is a number, as captured.
type promotionData struct {
	RepositoryKey string `json:"repository_key"`
	Name          string `json:"release_bundle_name"`
	Version       string `json:"release_bundle_version"`
	Environment   string `json:"environment"`
	Created       string `json:"created"`
	CreatedMillis int64  `json:"created_millis"`
	CreatedBy     string `json:"created_by"`
	ProjectKey    string `json:"project_key"`
	Message       string `json:"message,omitempty"`
}

// bundleV2Facts delivers a version's creation or a promotion, which is the
// event that names a stage.
func bundleV2Facts(name string, payload []byte) (Facts, bool, error) {
	var e relapi.BundleV2Event
	if err := decode(name, payload, &e); err != nil {
		return Facts{}, false, err
	}
	created, project := e.Created.UTC().Format(bundleV2Created), e.ProjectKey
	if project == "" {
		project = noProject
	}
	data := encode(bundleV2Data{
		RepositoryKey: e.RepositoryKey, Name: e.Name, Version: e.ReleaseVersion, Created: created,
		CreatedBy: e.CreatedBy, ProjectKey: project, Draft: e.Draft, Message: e.Message,
	})
	if e.Stage != "" {
		data = encode(promotionData{
			RepositoryKey: e.RepositoryKey, Name: e.Name, Version: e.ReleaseVersion, Environment: e.Stage,
			Created: created, CreatedMillis: e.Created.UnixMilli(),
			CreatedBy: e.CreatedBy, ProjectKey: project, Message: e.Message,
		})
	}
	return Facts{
		Data: data, ProjectKey: e.ProjectKey, BundleName: e.Name, BundleRepository: e.RepositoryKey, Stage: e.Stage, Actor: e.Actor,
	}, true, nil
}
