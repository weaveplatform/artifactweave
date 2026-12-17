package sql

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
)

// purposeInstanceKey seals the instance's Ed25519 private key; the row id is
// the instance id, so a key copied to another identity fails to open.
const purposeInstanceKey = "instance.private_key"

// Instance returns the store of this instance's identity (decision 0021).
func (s *Store) Instance() instance.InstanceStore { return instanceStore{s} }

type instanceStore struct{ s *Store }

const instanceCols = "instance_id, public_key, private_key, namespace_id, protocol_version, cloned_from, cloned_at"

// args returns the column values of id with its private key sealed.
func (i instanceStore) args(id instance.InstanceIdentity) ([]any, error) {
	sealed, err := i.s.Seal(purposeInstanceKey, id.InstanceID, string(id.PrivateKey))
	if err != nil {
		return nil, err
	}
	return []any{
		id.InstanceID,
		[]byte(id.PublicKey),
		sealed,
		id.NamespaceID,
		id.ProtocolVersion,
		id.ClonedFrom,
		dialect.Micros(id.ClonedAt),
	}, nil
}

func (i instanceStore) Init(ctx context.Context, id instance.InstanceIdentity) error {
	args, err := i.args(id)
	if err != nil {
		return err
	}
	// Lazy event-origin initialization can join a producer transaction. A
	// losing initializer must not abort that enclosing PostgreSQL unit.
	n, err := i.s.Exec(
		ctx,
		"init instance",
		dialect.InsertIgnore(
			"instance",
			[]string{"id", "instance_id", "public_key", "private_key", "namespace_id", "protocol_version", "cloned_from", "cloned_at"},
			[]string{"id"},
		),
		append([]any{1}, args...)...)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("instance identity exists: %w", kernel.ErrConflict)
	}
	return nil
}

func (i instanceStore) ID(ctx context.Context) (string, error) {
	var id string
	err := i.s.Q(ctx).QueryRowContext(ctx, "SELECT instance_id FROM instance WHERE id = 1").Scan(&id)
	return id, i.s.Wrap("read instance id", err)
}

func (i instanceStore) Get(ctx context.Context) (instance.InstanceIdentity, error) {
	var (
		out         instance.InstanceIdentity
		pub, sealed []byte
		clonedAt    sql.NullInt64
	)
	err := i.s.Q(ctx).QueryRowContext(ctx, "SELECT "+instanceCols+" FROM instance WHERE id = 1").
		Scan(&out.InstanceID, &pub, &sealed, &out.NamespaceID, &out.ProtocolVersion, &out.ClonedFrom, &clonedAt)
	if err != nil {
		return out, i.s.Wrap("get instance", err)
	}
	out.ClonedAt = dialect.FromMicros(clonedAt)
	if len(pub) > 0 {
		out.PublicKey = pub
	}
	priv, err := i.s.Unseal(purposeInstanceKey, out.InstanceID, sealed)
	if err != nil {
		return instance.InstanceIdentity{}, err
	}
	if priv != "" {
		out.PrivateKey = []byte(priv)
	}
	return out, nil
}

func (i instanceStore) NamespaceID(ctx context.Context) (string, error) {
	var id string
	err := i.s.Q(ctx).QueryRowContext(ctx, "SELECT namespace_id FROM instance WHERE id = 1").Scan(&id)
	return id, i.s.Wrap("read instance namespace", err)
}

func (i instanceStore) SetNamespaceIfEmpty(ctx context.Context, id string) error {
	// A competing writer can win without affecting the identity or sealed key.
	_, err := i.s.Exec(ctx, "set instance namespace", "UPDATE instance SET namespace_id = ? WHERE id = 1 AND namespace_id = ''", id)
	return err
}

func (i instanceStore) Update(ctx context.Context, id instance.InstanceIdentity) error {
	args, err := i.args(id)
	if err != nil {
		return err
	}
	return i.s.ExecOne(
		ctx,
		"update instance",
		"UPDATE instance SET instance_id = ?, public_key = ?, "+
			"private_key = ?, namespace_id = ?, protocol_version = ?, "+
			"cloned_from = ?, cloned_at = ? WHERE id = 1",
		args...)
}
