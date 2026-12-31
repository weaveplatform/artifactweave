package lifecycleproof

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	stagesPath    = "/access/api/v2/stages/"
	lifecyclePath = "/access/api/v2/lifecycle"

	defaultStage = "DEV"
	releaseStage = "PROD"
)

var (
	errStep     = errors.New("unknown step; use revision-1, revision-2, revision-3 or destroyed")
	errFixture  = errors.New("invalid fixture")
	errMismatch = errors.New("the server differs from the configuration")
	errState    = errors.New("invalid state file")
)

// stage is one stage of the reference's fixture output.
type stage struct {
	Name       string `json:"name"`
	Category   string `json:"category"`
	ProjectKey string `json:"project_key"`
}

func (s stage) scope() string {
	if s.ProjectKey == "" {
		return "global"
	}
	return "project"
}

// fixture is the reference's fixture output.
type fixture struct {
	Revision   int    `json:"revision"`
	ProjectKey string `json:"project_key"`
	Stages     struct {
		Global  stage `json:"global"`
		Project stage `json:"project"`
		Spare   stage `json:"spare"`
	} `json:"stages"`
	PromoteStages []string `json:"promote_stages"`
}

func (f fixture) stages() []stage {
	return []stage{f.Stages.Global, f.Stages.Project, f.Stages.Spare}
}

func readFixture(path string) (fixture, error) {
	var f fixture
	data, err := os.ReadFile(path)
	if err != nil {
		return f, fmt.Errorf("read the fixture: %w", err)
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return f, fmt.Errorf("%w: %w", errFixture, err)
	}
	// An empty name would read a collection instead of a stage, and an empty
	// project the global lifecycle, so a renamed output must not pass as one.
	if f.ProjectKey == "" || f.Stages.Project.ProjectKey != f.ProjectKey || len(f.PromoteStages) == 0 {
		return f, fmt.Errorf("%w: it needs project_key, the project's stage and promote_stages", errFixture)
	}
	for _, s := range f.stages() {
		if s.Name == "" || s.Category == "" {
			return f, fmt.Errorf("%w: a stage has no name or no category", errFixture)
		}
	}
	return f, nil
}

// stageTimes is the state file: the spare stage's times as revision-1 read
// them from the server.
type stageTimes struct {
	Created  int64 `json:"created"`
	Modified int64 `json:"modified"`
}

// Run performs one step of the proof against the server at baseURL.
// revision-1, revision-2 and revision-3 compare the server with the fixture of
// that revision; revision-1 writes statePath and revision-2 requires it.
// destroyed requires the fixture's stages to be gone and the global lifecycle
// untouched. The caller owns both files and the order of the steps.
func Run(ctx context.Context, step, fixturePath, statePath, baseURL, token string) error {
	if !slices.Contains([]string{"revision-1", "revision-2", "revision-3", "destroyed"}, step) {
		return errStep
	}
	f, err := readFixture(fixturePath)
	if err != nil {
		return err
	}
	c := client{http: &http.Client{Timeout: 10 * time.Second}, base: strings.TrimSuffix(baseURL, "/"), token: token}
	if step == "destroyed" {
		return destroyed(ctx, c, f)
	}
	if step != fmt.Sprintf("revision-%d", f.Revision) {
		return fmt.Errorf("%w: it is of revision %d", errFixture, f.Revision)
	}
	if err := configured(ctx, c, f); err != nil {
		return err
	}
	switch step {
	case "revision-1":
		return keepTimes(ctx, c, f.Stages.Spare, statePath)
	case "revision-2":
		return changedInPlace(ctx, c, f.Stages.Spare, statePath)
	default:
		return nil
	}
}

// configured compares every stage and the project's lifecycle with f.
func configured(ctx context.Context, c client, f fixture) error {
	for _, want := range f.stages() {
		got, err := c.stage(ctx, want)
		if err != nil {
			return err
		}
		if got.Name != want.Name || got.Category != want.Category || got.Scope != want.scope() || got.ProjectKey != want.ProjectKey {
			return fmt.Errorf("%w: stage %s reads name %q, category %q, scope %q, project %q; want category %q, scope %q, project %q",
				errMismatch, want.Name, got.Name, got.Category, got.Scope, got.ProjectKey, want.Category, want.scope(), want.ProjectKey)
		}
	}
	if err := c.lifecycle(ctx, f.ProjectKey, f.PromoteStages); err != nil {
		return err
	}
	var used []string
	if slices.Contains(f.PromoteStages, f.Stages.Project.Name) {
		used = []string{f.ProjectKey}
	}
	project, err := c.stage(ctx, f.Stages.Project)
	if err != nil {
		return err
	}
	if !slices.Equal(project.UsedInLifecycles, used) {
		return fmt.Errorf("%w: stage %s is used in the lifecycles %q, want %q", errMismatch, project.Name, project.UsedInLifecycles, used)
	}
	return c.environment(ctx, f.Stages.Project)
}

func keepTimes(ctx context.Context, c client, spare stage, statePath string) error {
	got, err := c.stage(ctx, spare)
	if err != nil {
		return err
	}
	data, err := json.Marshal(got.stageTimes)
	if err != nil {
		return fmt.Errorf("encode the state file: %w", err)
	}
	if err := os.WriteFile(statePath, data, 0o600); err != nil {
		return fmt.Errorf("write the state file: %w", err)
	}
	return nil
}

// changedInPlace tells an update from a replacement: both leave a stage with
// the new category, and only the first keeps the time of its creation.
func changedInPlace(ctx context.Context, c client, spare stage, statePath string) error {
	data, err := os.ReadFile(statePath)
	if err != nil {
		return fmt.Errorf("read the state file that revision-1 writes: %w", err)
	}
	var before stageTimes
	if err := json.Unmarshal(data, &before); err != nil {
		return fmt.Errorf("%w: %w", errState, err)
	}
	if before.Created == 0 || before.Modified == 0 {
		return fmt.Errorf("%w: it has no times", errState)
	}
	after, err := c.stage(ctx, spare)
	if err != nil {
		return err
	}
	if after.Created != before.Created {
		return fmt.Errorf("%w: stage %s was created at %d and now reads %d", errMismatch, spare.Name, before.Created, after.Created)
	}
	if after.Modified <= before.Modified {
		return fmt.Errorf("%w: stage %s reads modified %d, want later than %d", errMismatch, spare.Name, after.Modified, before.Modified)
	}
	return nil
}

func destroyed(ctx context.Context, c client, f fixture) error {
	for _, s := range f.stages() {
		if err := c.get(ctx, stagePath(s), http.StatusNotFound, nil); err != nil {
			return err
		}
	}
	return c.lifecycle(ctx, "", []string{defaultStage})
}

// client reads the server's Access API.
type client struct {
	http  *http.Client
	base  string
	token string
}

// get requires want of path and decodes the body into out unless out is nil.
func (c client) get(ctx context.Context, path string, want int, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, http.NoBody)
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != want {
		return fmt.Errorf("%w: GET %s answered %d, want %d", errMismatch, path, resp.StatusCode, want)
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("GET %s: decode the answer: %w", path, err)
	}
	return nil
}

func inProject(path, projectKey string) string {
	if projectKey == "" {
		return path
	}
	return path + "?project_key=" + url.QueryEscape(projectKey)
}

func stagePath(s stage) string {
	return inProject(stagesPath+url.PathEscape(s.Name), s.ProjectKey)
}

type servedStage struct {
	stage
	stageTimes
	Scope            string   `json:"scope"`
	UsedInLifecycles []string `json:"used_in_lifecycles"`
}

func (c client) stage(ctx context.Context, s stage) (servedStage, error) {
	var got servedStage
	err := c.get(ctx, stagePath(s), http.StatusOK, &got)
	return got, err
}

// lifecycle requires the lifecycle of projectKey, or the global one, to be
// promote in that order and then PROD.
func (c client) lifecycle(ctx context.Context, projectKey string, promote []string) error {
	var got struct {
		ReleaseStage string `json:"release_stage"`
		Categories   []struct {
			Category string `json:"category"`
			Stages   []struct {
				Name string `json:"name"`
			} `json:"stages"`
		} `json:"categories"`
	}
	path := inProject(lifecyclePath, projectKey)
	if err := c.get(ctx, path, http.StatusOK, &got); err != nil {
		return err
	}
	var order []string
	for _, category := range got.Categories {
		for _, s := range category.Stages {
			order = append(order, category.Category+":"+s.Name)
		}
	}
	want := make([]string, 0, len(promote)+1)
	for _, name := range promote {
		want = append(want, "promote:"+name)
	}
	want = append(want, "release:"+releaseStage)
	if !slices.Equal(order, want) || got.ReleaseStage != releaseStage {
		return fmt.Errorf("%w: GET %s lists %q and the release stage %q, want %q", errMismatch, path, order, got.ReleaseStage, want)
	}
	return nil
}

// environment requires the project's environments to list s: a stage and an
// environment are one record (ADR 0013).
func (c client) environment(ctx context.Context, s stage) error {
	var got []struct {
		Name string `json:"name"`
	}
	path := "/access/api/v1/projects/" + url.PathEscape(s.ProjectKey) + "/environments"
	if err := c.get(ctx, path, http.StatusOK, &got); err != nil {
		return err
	}
	for _, e := range got {
		if e.Name == s.Name {
			return nil
		}
	}
	return fmt.Errorf("%w: GET %s does not list %s", errMismatch, path, s.Name)
}
