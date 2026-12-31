package sql

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
)

func (p projectStore) Lifecycle(ctx context.Context, projectKey string) ([]string, bool, error) {
	stages, err := p.keys(ctx, "lifecycle stages of "+projectKey,
		"SELECT stage FROM lifecycle_stages WHERE project_key = ? ORDER BY position", projectKey)
	if err != nil || len(stages) > 0 {
		return stages, err == nil, err
	}
	stored, err := p.s.Exists(ctx, "find lifecycle "+projectKey,
		"SELECT 1 FROM lifecycles WHERE project_key = ?", projectKey)
	return nil, stored, err
}

func (p projectStore) PutLifecycle(ctx context.Context, projectKey string, stages []string) error {
	return p.tx(ctx, func(ctx context.Context) error {
		if err := p.requireProject(ctx, projectKey); err != nil {
			return err
		}
		op := "put lifecycle " + projectKey
		if err := p.deleteLifecycle(ctx, op, projectKey); err != nil {
			return err
		}
		if _, err := p.s.Exec(ctx, op, "INSERT INTO lifecycles (project_key) VALUES (?)", projectKey); err != nil {
			return err
		}
		for i, stage := range stages {
			if _, err := p.s.Exec(ctx, op,
				dialect.Insert("lifecycle_stages", []string{"project_key", "position", "stage"}),
				projectKey, i, stage); err != nil {
				return err
			}
		}
		return nil
	})
}

func (p projectStore) deleteLifecycle(ctx context.Context, op, projectKey string) error {
	for _, table := range []string{"lifecycle_stages", "lifecycles"} {
		if _, err := p.s.Exec(ctx, op, fmt.Sprintf("DELETE FROM %s WHERE project_key = ?", table), projectKey); err != nil {
			return err
		}
	}
	return nil
}

func (p projectStore) StoredLifecycles(ctx context.Context) ([]string, error) {
	return p.keys(ctx, "stored lifecycles", "SELECT project_key FROM lifecycles ORDER BY project_key")
}

func (p projectStore) LifecyclesNaming(ctx context.Context, stage string) ([]string, error) {
	return p.keys(ctx, "lifecycles naming "+stage,
		"SELECT project_key FROM lifecycle_stages WHERE stage = ? ORDER BY project_key", stage)
}

// keys reads a query of one text column.
func (p projectStore) keys(ctx context.Context, op, query string, args ...any) ([]string, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	var out []string
	err := p.s.Rows(ctx, op, query, args, func(r *sql.Rows) error {
		var v string
		err := r.Scan(&v)
		out = append(out, v)
		return err //nolint:wrapcheck // wrapped by Rows
	})
	return out, err
}
