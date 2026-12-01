package config

import (
	"errors"
	"testing"
	"time"
)

// The PostgreSQL pool is bounded by default (#2061), takes each setting
// from the file, the environment and a flag in that order of precedence,
// and refuses a bound or an idle count below one, which database/sql would
// read as no bound and no idle connection, and a negative duration.
func TestUnitDatabasePoolConfig(t *testing.T) {
	d := Default().Database
	if d.MaxOpenConns != 25 || d.MaxIdleConns != 25 || d.ConnMaxLifetime != 0 ||
		d.ConnMaxIdleTime != 5*time.Minute {
		t.Fatalf("defaults: %+v", d)
	}
	file := writeFile(t, "database:\n  max_open_conns: 10\n  max_idle_conns: 4\n"+
		"  conn_max_lifetime: 30m\n  conn_max_idle_time: 1m\n")
	cfg, err := Load(LoadOptions{File: file})
	if err != nil || cfg.Database.MaxOpenConns != 10 || cfg.Database.MaxIdleConns != 4 ||
		cfg.Database.ConnMaxLifetime != 30*time.Minute ||
		cfg.Database.ConnMaxIdleTime != time.Minute {
		t.Fatalf("file: %+v %v", cfg.Database, err)
	}
	env := envOf(map[string]string{
		"ARTIFACTWEAVE_DATABASE_MAX_OPEN_CONNS":     "20",
		"ARTIFACTWEAVE_DATABASE_CONN_MAX_IDLE_TIME": "0s",
	})
	cfg, err = Load(LoadOptions{File: file, Env: env})
	if err != nil || cfg.Database.MaxOpenConns != 20 || cfg.Database.MaxIdleConns != 4 ||
		cfg.Database.ConnMaxIdleTime != 0 {
		t.Fatalf("env: %+v %v", cfg.Database, err)
	}
	cfg, err = Load(LoadOptions{
		File: file, Env: env, Flags: map[string]string{"database.max_open_conns": "30"},
	})
	if err != nil || cfg.Database.MaxOpenConns != 30 {
		t.Fatalf("flags: %+v %v", cfg.Database, err)
	}
	// An idle count above the bound is accepted: database/sql lowers it, so
	// lowering max_open_conns alone needs no second setting.
	cfg, err = Load(LoadOptions{Flags: map[string]string{"database.max_open_conns": "5"}})
	if err != nil || cfg.Database.MaxIdleConns != 25 {
		t.Fatalf("open below idle: %+v %v", cfg.Database, err)
	}
	for _, flags := range []map[string]string{
		{"database.max_open_conns": "0"},
		{"database.max_open_conns": "-1"},
		{"database.max_idle_conns": "0"},
		{"database.max_idle_conns": "-2"},
		{"database.conn_max_lifetime": "-1s"},
		{"database.conn_max_idle_time": "-1m"},
		{"database.max_open_conns": "many"},
		{"database.conn_max_lifetime": "soon"},
	} {
		if _, err := Load(LoadOptions{Flags: flags}); !errors.Is(err, ErrInvalidValue) {
			t.Errorf("%v: %v, want ErrInvalidValue", flags, err)
		}
	}
	unknown := map[string]string{"database.pool_size": "5"}
	if _, err := Load(LoadOptions{Flags: unknown}); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("an unknown database key: %v", err)
	}
	file = writeFile(t, "database:\n  max_conns: 5\n")
	if _, err := Load(LoadOptions{File: file}); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("an unknown database file key: %v", err)
	}
}
