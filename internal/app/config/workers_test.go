package config

import (
	"errors"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
)

// TestUnitWorkersDefaults: the workers block defaults to JFrog's documented
// limits, a call depth of 5 among them, with min(4, GOMAXPROCS) helpers and
// an empty allow list.
func TestUnitWorkersDefaults(t *testing.T) {
	got := Default().WorkerLimits()
	want := workersapi.Limits{
		Timeout: 20 * time.Second, CallTimeout: 5 * time.Second, MemoryLimit: 64 << 20, CPULimit: time.Second,
		MaxCallDepth: 5, PayloadLimit: 100 << 10, SourceLimit: 100000, Hosts: min(4, runtime.GOMAXPROCS(0)),
		QueueTimeout: 30 * time.Second, HostRecycleAfter: 1000,
		// The history is off by default, as 7.x's self-managed default is
		// (the user's decision on #2253); its bounds are 7.x's.
		HistoryEnabled: false, HistoryMaxAge: 360 * time.Hour, HistoryMaxEntries: 100, HistoryMaxEntrySize: 130 << 10,
	}
	if got.HTTPAllowList != nil || !equalLimits(got, want) {
		t.Fatalf("defaults %+v, want %+v", got, want)
	}
	if err := Default().Validate(); err != nil {
		t.Fatal(err)
	}
}

func equalLimits(a, b workersapi.Limits) bool {
	return slices.Equal(a.HTTPAllowList, b.HTTPAllowList) &&
		a.Timeout == b.Timeout && a.CallTimeout == b.CallTimeout && a.MemoryLimit == b.MemoryLimit &&
		a.CPULimit == b.CPULimit && a.MaxCallDepth == b.MaxCallDepth && a.PayloadLimit == b.PayloadLimit &&
		a.SourceLimit == b.SourceLimit && a.Hosts == b.Hosts && a.QueueTimeout == b.QueueTimeout &&
		a.HostRecycleAfter == b.HostRecycleAfter && a.HistoryEnabled == b.HistoryEnabled &&
		a.HistoryMaxAge == b.HistoryMaxAge && a.HistoryMaxEntries == b.HistoryMaxEntries &&
		a.HistoryMaxEntrySize == b.HistoryMaxEntrySize
}

// TestUnitWorkersPrecedence: each workers key is taken from the file, the
// environment and a flag, a flag winning over the environment and the
// environment over the file.
func TestUnitWorkersPrecedence(t *testing.T) {
	file := writeFile(t, "workers:\n  source_limit: 2000\n  max_call_depth: 2\n  memory_limit: 32MiB\n"+
		"  http_allow_list: [file.example]\n")
	cfg, err := Load(LoadOptions{File: file})
	if err != nil || cfg.Workers.SourceLimit != 2000 || cfg.Workers.MaxCallDepth != 2 ||
		cfg.Workers.MemoryLimit != 32<<20 || !slices.Equal(cfg.Workers.HTTPAllowList, []string{"file.example"}) {
		t.Fatalf("file: %+v %v", cfg.Workers, err)
	}
	env := envOf(map[string]string{
		"ARTIFACTWEAVE_WORKERS_SOURCE_LIMIT":    "3000",
		"ARTIFACTWEAVE_WORKERS_MAX_CALL_DEPTH":  "4",
		"ARTIFACTWEAVE_WORKERS_HTTP_ALLOW_LIST": "env.example:443",
	})
	cfg, err = Load(LoadOptions{File: file, Env: env})
	if err != nil || cfg.Workers.SourceLimit != 3000 || cfg.Workers.MaxCallDepth != 4 ||
		cfg.Workers.MemoryLimit != 32<<20 || !slices.Equal(cfg.Workers.HTTPAllowList, []string{"env.example:443"}) {
		t.Fatalf("env: %+v %v", cfg.Workers, err)
	}
	cfg, err = Load(LoadOptions{File: file, Env: env, Flags: map[string]string{
		"workers.source_limit": "4000", "workers.http_allow_list": "",
	}})
	if err != nil || cfg.Workers.SourceLimit != 4000 || cfg.Workers.MaxCallDepth != 4 ||
		cfg.Workers.HTTPAllowList != nil {
		t.Fatalf("flags: %+v %v", cfg.Workers, err)
	}
	if cfg.WorkerLimits().SourceLimit != 4000 {
		t.Fatalf("limits %+v", cfg.WorkerLimits())
	}
}

// TestUnitWorkersRefusals: an unknown workers key, a zero or negative
// limit, a memory limit below 8MiB, an unparseable value and an allow-list
// entry that is not host, host:port, *.domain or an origin are refused at
// load, naming the key.
func TestUnitWorkersRefusals(t *testing.T) {
	if _, err := Load(LoadOptions{Flags: map[string]string{"workers.max_depth": "5"}}); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("unknown flag key: %v", err)
	}
	if _, err := Load(LoadOptions{File: writeFile(t, "workers:\n  max_depth: 5\n")}); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("unknown file key: %v", err)
	}
	// A history key that does not exist is refused by the strict YAML, in
	// the file and as a flag.
	if _, err := Load(LoadOptions{File: writeFile(t, "workers:\n  history_max_size: 5\n")}); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("unknown history file key: %v", err)
	}
	if _, err := Load(LoadOptions{Flags: map[string]string{"workers.history_on": "true"}}); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("unknown history flag key: %v", err)
	}
	for key, bad := range map[string]string{
		"workers.timeout":                "0s",
		"workers.call_timeout":           "-1s",
		"workers.cpu_limit":              "0s",
		"workers.max_call_depth":         "0",
		"workers.payload_limit":          "0",
		"workers.source_limit":           "-3",
		"workers.hosts":                  "0",
		"workers.queue_timeout":          "0s",
		"workers.host_recycle_after":     "0",
		"workers.memory_limit":           "4MiB",
		"workers.history_max_age":        "0s",
		"workers.history_max_entries":    "0",
		"workers.history_max_entry_size": "0",
	} {
		_, err := Load(LoadOptions{Flags: map[string]string{key: bad}})
		if !errors.Is(err, ErrInvalidValue) || !strings.Contains(err.Error(), key) {
			t.Errorf("%s=%s: %v", key, bad, err)
		}
	}
	for key, bad := range map[string]string{
		"workers.timeout":         "soon",
		"workers.hosts":           "many",
		"workers.payload_limit":   "big",
		"workers.history_enabled": "maybe",
	} {
		_, err := Load(LoadOptions{Flags: map[string]string{key: bad}})
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s=%s: %v", key, bad, err)
		}
	}
	for _, entry := range []string{
		"api.example.com/path", "user@api.example.com", "*.*.example.com", "a.*.example.com", "*example.com",
		"*.192.0.2.1", "ftp://api.example.com", "https://api.example.com/path", "https://u@api.example.com",
		"https://api.example.com?q", "https://api.example.com:0", "https://*.example.com", "https://",
		"api.example.com:0", "api.example.com:70000", "api.example.com:http", "-bad.example.com",
		"bad-.example.com", "a..example.com", ":443", strings.Repeat("a", 64) + ".example.com",
		strings.Repeat("a.", 127) + "aa",
	} {
		_, err := Load(LoadOptions{Flags: map[string]string{"workers.http_allow_list": entry}})
		if !errors.Is(err, ErrInvalidValue) || !strings.Contains(err.Error(), "workers.http_allow_list") {
			t.Errorf("allow-list entry %q: %v", entry, err)
		}
	}
	good := "api.example.com,hooks.example.com:8443,192.0.2.7,[2001:db8::1]:443,2001:db8::2,localhost," +
		"*.example.com,*.example.org:8443,https://svc.internal:8443,http://10.0.0.5,https://[2001:db8::3]/"
	cfg, err := Load(LoadOptions{Flags: map[string]string{"workers.http_allow_list": good}})
	if err != nil || len(cfg.Workers.HTTPAllowList) != 11 {
		t.Fatalf("valid entries: %v %v", cfg.Workers.HTTPAllowList, err)
	}
}

// TestUnitWorkersHistoryKeys: the four history keys are read from the
// file, the environment and a flag, and reach the module's limits.
func TestUnitWorkersHistoryKeys(t *testing.T) {
	file := writeFile(t, "workers:\n  history_enabled: true\n  history_max_age: 24h\n"+
		"  history_max_entries: 7\n  history_max_entry_size: 1KiB\n")
	cfg, err := Load(LoadOptions{File: file})
	if err != nil {
		t.Fatal(err)
	}
	l := cfg.WorkerLimits()
	if !l.HistoryEnabled || l.HistoryMaxAge != 24*time.Hour || l.HistoryMaxEntries != 7 || l.HistoryMaxEntrySize != 1<<10 {
		t.Fatalf("file: %+v", l)
	}
	cfg, err = Load(LoadOptions{File: file, Env: envOf(map[string]string{
		"ARTIFACTWEAVE_WORKERS_HISTORY_ENABLED": "false", "ARTIFACTWEAVE_WORKERS_HISTORY_MAX_ENTRIES": "9",
	}), Flags: map[string]string{"workers.history_max_age": "1h"}})
	if err != nil {
		t.Fatal(err)
	}
	if l = cfg.WorkerLimits(); l.HistoryEnabled || l.HistoryMaxEntries != 9 || l.HistoryMaxAge != time.Hour {
		t.Fatalf("env and flags: %+v", l)
	}
}

// TestUnitWorkersConfigBounds: the values the worker-host pool cannot run
// with stop startup when the configuration file sets them, with an error
// that names the key (RT-03).
func TestUnitWorkersConfigBounds(t *testing.T) {
	for _, c := range []struct{ file, key string }{
		{"workers:\n  hosts: 0\n", "workers.hosts"},
		{"workers:\n  memory_limit: 1MiB\n", "workers.memory_limit"},
		{"workers:\n  queue_timeout: -1s\n", "workers.queue_timeout"},
		{"workers:\n  host_recycle_after: 0\n", "workers.host_recycle_after"},
	} {
		_, err := Load(LoadOptions{File: writeFile(t, c.file)})
		if !errors.Is(err, ErrInvalidValue) || !strings.Contains(err.Error(), c.key) {
			t.Errorf("%q: %v, want an invalid value naming %s", c.file, err, c.key)
		}
	}
	cfg, err := Load(LoadOptions{File: writeFile(t, "workers:\n  hosts: 1\n  memory_limit: 8MiB\n")})
	if err != nil || cfg.Workers.Hosts != 1 || cfg.Workers.MemoryLimit != 8<<20 {
		t.Fatalf("the lowest accepted values: %+v, %v", cfg.Workers, err)
	}
}
