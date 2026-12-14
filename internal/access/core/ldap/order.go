package ldap

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
)

const orderKey = "connections"

func (s Service) savedOrder(ctx context.Context) ([]string, error) {
	d, err := s.Configs.Get(ctx, configdoc.ConfigLDAPOrder, orderKey)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("ldap: read order: %w", err)
	}
	var keys []string
	if err := json.Unmarshal(d.Document, &keys); err != nil || keys == nil {
		return nil, fmt.Errorf("ldap: invalid stored order: %w", kernel.ErrStore)
	}
	return keys, nil
}

func (s Service) saveOrder(ctx context.Context, keys []string) error {
	body, err := json.Marshal(keys)
	if err != nil {
		return fmt.Errorf("ldap: encode order: %w", err)
	}
	if err := s.Configs.Put(ctx, configdoc.ConfigDocument{
		Kind: configdoc.ConfigLDAPOrder, Key: orderKey, Document: body, Updated: s.now(),
	}); err != nil {
		return fmt.Errorf("ldap: save order: %w", err)
	}
	return nil
}

// Reorder validates the permutation and saves it under the caller's administration guard.
func (s Service) Reorder(ctx context.Context, keys []string) error {
	if keys == nil {
		return refuse("", "a JSON array of LDAP connection keys is required")
	}
	all, err := s.all(ctx)
	if err != nil {
		return err
	}
	seen := make(map[string]bool, len(all))
	for _, st := range all {
		seen[st.conn.Key] = false
	}
	for _, key := range keys {
		used, known := seen[key]
		if !known {
			return ErrNotFound
		}
		if used {
			return refuse("", "each LDAP connection key must appear only once")
		}
		seen[key] = true
	}
	if len(keys) != len(all) {
		return refuse("", "every LDAP connection key is required")
	}
	return s.saveOrder(ctx, keys)
}

// ordered reads the effective precedence in the caller's guarded transaction.
// Newly created connections follow the saved keys in their original key order.
func (s Service) ordered(ctx context.Context) ([]stored, error) {
	all, err := s.all(ctx)
	if err != nil || len(all) < 2 {
		return all, err
	}
	keys, err := s.savedOrder(ctx)
	if err != nil || len(keys) == 0 {
		return all, err
	}
	rank := make(map[string]int, len(keys))
	for i, key := range keys {
		rank[key] = i + 1
	}
	position := func(st stored) int {
		return cmp.Or(rank[st.conn.Key], len(keys)+1)
	}
	fallback := enabledKeys(all)
	slices.SortStableFunc(all, func(a, b stored) int { return cmp.Compare(position(a), position(b)) })

	// A bind may be in flight, or cached, when the preference changes. Bind
	// the effective connection revision to the enabled directory sequence.
	// Canonical order keeps pre-existing proofs valid across an upgrade.
	enabled := enabledKeys(all)
	if !slices.Equal(fallback, enabled) {
		sum := sha256.Sum256([]byte(strings.Join(enabled, "\x00")))
		stamp := hex.EncodeToString(sum[:])
		for i := range all {
			all[i].revision += "." + stamp
		}
	}
	return all, nil
}

func enabledKeys(all []stored) []string {
	var keys []string
	for _, st := range all {
		if st.conn.Enabled {
			keys = append(keys, st.conn.Key)
		}
	}
	return keys
}
