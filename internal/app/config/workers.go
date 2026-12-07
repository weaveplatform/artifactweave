package config

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
)

// minWorkerMemoryLimit is the smallest workers.memory_limit accepted: below
// it a helper cannot hold the runtime and a worker's own heap, so every
// execution would fail on its limit.
const minWorkerMemoryLimit ByteSize = 8 << 20

// Workers holds the workers.* limits (decision 0026, baseline rule 9):
// JFrog's documented defaults, each configurable. The workers module reads
// them as workersapi.Limits (WorkerLimits).
type Workers struct {
	Timeout          time.Duration `yaml:"timeout"`
	CallTimeout      time.Duration `yaml:"call_timeout"`
	MemoryLimit      ByteSize      `yaml:"memory_limit"`
	CPULimit         time.Duration `yaml:"cpu_limit"`
	MaxCallDepth     int           `yaml:"max_call_depth"`
	PayloadLimit     ByteSize      `yaml:"payload_limit"`
	SourceLimit      int           `yaml:"source_limit"`
	Hosts            int           `yaml:"hosts"`
	QueueTimeout     time.Duration `yaml:"queue_timeout"`
	HostRecycleAfter int           `yaml:"host_recycle_after"`
	// HTTPAllowList is set from the environment or a flag as a
	// comma-separated list.
	HTTPAllowList []string `yaml:"http_allow_list"`
	// The execution history: off by default, as in 7.x.
	HistoryEnabled      bool          `yaml:"history_enabled"`
	HistoryMaxAge       time.Duration `yaml:"history_max_age"`
	HistoryMaxEntries   int           `yaml:"history_max_entries"`
	HistoryMaxEntrySize ByteSize      `yaml:"history_max_entry_size"`
}

// defaultWorkers is the block with workersapi's defaults.
func defaultWorkers() Workers {
	l := workersapi.DefaultLimits()
	return Workers{
		Timeout: l.Timeout, CallTimeout: l.CallTimeout, MemoryLimit: ByteSize(l.MemoryLimit),
		CPULimit: l.CPULimit, MaxCallDepth: l.MaxCallDepth, PayloadLimit: ByteSize(l.PayloadLimit),
		SourceLimit: l.SourceLimit, Hosts: l.Hosts, QueueTimeout: l.QueueTimeout,
		HostRecycleAfter: l.HostRecycleAfter, HistoryEnabled: l.HistoryEnabled, HistoryMaxAge: l.HistoryMaxAge,
		HistoryMaxEntries: l.HistoryMaxEntries, HistoryMaxEntrySize: ByteSize(l.HistoryMaxEntrySize),
	}
}

// workerKeys are the workers.* keys, in the configuration reference's order.
var workerKeys = []string{
	"workers.timeout",
	"workers.call_timeout",
	"workers.memory_limit",
	"workers.cpu_limit",
	"workers.max_call_depth",
	"workers.payload_limit",
	"workers.source_limit",
	"workers.hosts",
	"workers.queue_timeout",
	"workers.host_recycle_after",
	"workers.http_allow_list",
	"workers.history_enabled",
	"workers.history_max_age",
	"workers.history_max_entries",
	"workers.history_max_entry_size",
}

// setWorkers assigns one key under workers; sub is the key without that
// prefix.
func setWorkers(w *Workers, sub, key, value string) error {
	durations := map[string]*time.Duration{
		"timeout": &w.Timeout, "call_timeout": &w.CallTimeout, "cpu_limit": &w.CPULimit,
		"queue_timeout": &w.QueueTimeout, "history_max_age": &w.HistoryMaxAge,
	}
	ints := map[string]*int{
		"max_call_depth": &w.MaxCallDepth, "source_limit": &w.SourceLimit, "hosts": &w.Hosts,
		"host_recycle_after": &w.HostRecycleAfter, "history_max_entries": &w.HistoryMaxEntries,
	}
	sizes := map[string]*ByteSize{
		"memory_limit": &w.MemoryLimit, "payload_limit": &w.PayloadLimit,
		"history_max_entry_size": &w.HistoryMaxEntrySize,
	}
	if sub == "history_enabled" {
		return setBool(&w.HistoryEnabled, key, value)
	}
	if dst, ok := durations[sub]; ok {
		return setDuration(dst, key, value)
	}
	if dst, ok := ints[sub]; ok {
		return setInt(dst, key, value)
	}
	if dst, ok := sizes[sub]; ok {
		return setByteSize(dst, key, value)
	}
	if sub != "http_allow_list" {
		return fmt.Errorf("%w: %q", ErrUnknownKey, key)
	}
	w.HTTPAllowList = nil
	for entry := range strings.SplitSeq(value, ",") {
		if entry = strings.TrimSpace(entry); entry != "" {
			w.HTTPAllowList = append(w.HTTPAllowList, entry)
		}
	}
	return nil
}

func (w Workers) validate() []error {
	var errs []error
	positive := func(key string, ok bool) {
		if !ok {
			errs = append(errs, fmt.Errorf("%w: %s must be more than zero", ErrInvalidValue, key))
		}
	}
	positive("workers.timeout", w.Timeout > 0)
	positive("workers.call_timeout", w.CallTimeout > 0)
	positive("workers.cpu_limit", w.CPULimit > 0)
	positive("workers.max_call_depth", w.MaxCallDepth > 0)
	positive("workers.payload_limit", w.PayloadLimit > 0)
	positive("workers.source_limit", w.SourceLimit > 0)
	positive("workers.hosts", w.Hosts > 0)
	positive("workers.queue_timeout", w.QueueTimeout > 0)
	positive("workers.host_recycle_after", w.HostRecycleAfter > 0)
	positive("workers.history_max_age", w.HistoryMaxAge > 0)
	positive("workers.history_max_entries", w.HistoryMaxEntries > 0)
	positive("workers.history_max_entry_size", w.HistoryMaxEntrySize > 0)
	if w.MemoryLimit < minWorkerMemoryLimit {
		errs = append(errs, fmt.Errorf("%w: workers.memory_limit %s is below %s",
			ErrInvalidValue, w.MemoryLimit, minWorkerMemoryLimit))
	}
	for _, entry := range w.HTTPAllowList {
		if !validAllowEntry(entry) {
			errs = append(errs, fmt.Errorf("%w: workers.http_allow_list entry %q is not host, host:port, *.domain or an origin",
				ErrInvalidValue, entry))
		}
	}
	return errs
}

// validAllowEntry reports whether entry is a form the workers runtime
// matches (internal/workers/core/runctx): a host name or IP address,
// optionally with a port from 1 to 65535; *.domain, which matches its
// subdomains; or an exact origin, scheme://host[:port] with http or https
// and nothing after the authority, which also grants that origin's private
// addresses. A path, query, user or other wildcard would never match.
func validAllowEntry(entry string) bool {
	if strings.Contains(entry, "://") {
		u, err := url.Parse(entry)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil ||
			(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
			return false
		}
		host := u.Hostname()
		if p := u.Port(); p != "" || strings.HasSuffix(u.Host, ":") {
			host = net.JoinHostPort(host, p)
		}
		return validAllowHost(host)
	}
	if rest, ok := strings.CutPrefix(entry, "*."); ok {
		return !strings.Contains(rest, "*") && net.ParseIP(rest) == nil && validAllowHost(rest)
	}
	return validAllowHost(entry)
}

// validAllowHost reports whether entry is a host name or IP address,
// optionally with a port from 1 to 65535.
func validAllowHost(entry string) bool {
	host := entry
	if h, port, err := net.SplitHostPort(entry); err == nil {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 {
			return false
		}
		host = h
	}
	if net.ParseIP(host) != nil {
		return true
	}
	if host == "" || len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if !validHostLabel(label) {
			return false
		}
	}
	return true
}

// validHostLabel reports whether label is a DNS label: 1 to 63 letters,
// digits and hyphens, not starting or ending with a hyphen.
func validHostLabel(label string) bool {
	if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for _, r := range label {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

// WorkerLimits is the workers.* block as the workers module takes it.
func (c Config) WorkerLimits() workersapi.Limits {
	w := c.Workers
	return workersapi.Limits{
		Timeout: w.Timeout, CallTimeout: w.CallTimeout, MemoryLimit: int64(w.MemoryLimit),
		CPULimit: w.CPULimit, MaxCallDepth: w.MaxCallDepth, PayloadLimit: int64(w.PayloadLimit),
		SourceLimit: w.SourceLimit, Hosts: w.Hosts, QueueTimeout: w.QueueTimeout,
		HostRecycleAfter: w.HostRecycleAfter, HTTPAllowList: w.HTTPAllowList,
		HistoryEnabled: w.HistoryEnabled, HistoryMaxAge: w.HistoryMaxAge,
		HistoryMaxEntries: w.HistoryMaxEntries, HistoryMaxEntrySize: int64(w.HistoryMaxEntrySize),
	}
}
