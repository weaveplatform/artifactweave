package sql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/model"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
)

// Webhooks returns the webhook store: subscriptions, their handlers' sealed
// secrets and the delivery records (decision 0011).
func (s *Store) Webhooks() port.WebhookStore { return webhookStore{s} }

// webhookStore keeps webhooks, webhook_secrets and webhook_deliveries.
type webhookStore struct{ s *Store }

// purposeWebhookSecret is the sealing purpose of webhook_secrets.value.
const purposeWebhookSecret = "webhook_secrets.value" // #nosec G101 -- a column name, not a credential

// webhookDoc is the document column of a subscription. The handlers'
// secret values are tagged out of JSON, so the document never holds one.
type webhookDoc struct {
	EventTypes []string               `json:"event_types,omitempty"`
	Criteria   model.WebhookCriteria  `json:"criteria"`
	Handlers   []model.WebhookHandler `json:"handlers,omitempty"`
}

const webhookCols = "key, project_key, description, enabled, debug, domain, created_at, updated_at, doc"

func webhookArgs(w model.WebhookSubscription) ([]any, error) {
	doc, err := dialect.ToJSON(
		webhookDoc{EventTypes: w.EventTypes, Criteria: w.Criteria, Handlers: w.Handlers},
	)
	if err != nil {
		return nil, err
	}
	return []any{
		w.Key, w.ProjectKey, w.Description, w.Enabled, w.Debug, w.Domain,
		dialect.Micros(w.Created), dialect.Micros(w.Updated), doc,
	}, nil
}

// secretID is the row id a webhook secret is sealed under.
func secretID(key string, handler int, name string) string {
	return fmt.Sprintf("%s/%d/%s", key, handler, name)
}

// putSecrets replaces a subscription's sealed secrets: each handler's single
// secret under the name "" and each custom webhook secret under its name.
func (w webhookStore) putSecrets(ctx context.Context, v model.WebhookSubscription) error {
	if _, err := w.s.Exec(ctx, "put webhook secrets "+v.Key,
		"DELETE FROM webhook_secrets WHERE webhook_key = ?", v.Key); err != nil {
		return err
	}
	put := func(i int, name, value string) error {
		if value == "" {
			return nil
		}
		sealed, err := w.s.Seal(purposeWebhookSecret, secretID(v.Key, i, name), value)
		if err != nil {
			return err
		}
		_, err = w.s.Exec(ctx, "put webhook secret "+v.Key, dialect.Upsert("webhook_secrets",
			[]string{"webhook_key", "handler_index", "name", "value"},
			[]string{"webhook_key", "handler_index", "name"}), v.Key, i, name, sealed)
		return err
	}
	for i, h := range v.Handlers {
		if err := put(i, "", h.Secret); err != nil {
			return err
		}
		for _, sec := range h.Secrets {
			if err := put(i, sec.Name, sec.Value); err != nil {
				return err
			}
		}
	}
	return nil
}

// fillSecrets opens a subscription's sealed secrets into its handlers.
func (w webhookStore) fillSecrets(ctx context.Context, v *model.WebhookSubscription) error {
	type slot struct {
		handler int
		name    string
	}
	sealed := map[slot][]byte{}
	err := w.s.Rows(
		ctx,
		"get webhook secrets "+v.Key,
		"SELECT handler_index, name, value FROM webhook_secrets WHERE webhook_key = ?",
		[]any{v.Key},
		func(r *sql.Rows) error {
			var (
				k   slot
				val []byte
			)
			err := r.Scan(&k.handler, &k.name, &val)
			sealed[k] = val
			return err //nolint:wrapcheck // wrapped by Rows
		},
	)
	if err != nil {
		return err
	}
	open := func(i int, name string) (string, error) {
		return w.s.Unseal(purposeWebhookSecret, secretID(v.Key, i, name), sealed[slot{i, name}])
	}
	for i := range v.Handlers {
		h := &v.Handlers[i]
		if h.Secret, err = open(i, ""); err != nil {
			return err
		}
		for j := range h.Secrets {
			if h.Secrets[j].Value, err = open(i, h.Secrets[j].Name); err != nil {
				return err
			}
		}
	}
	return nil
}

func scanWebhook(row interface{ Scan(...any) error }) (model.WebhookSubscription, error) {
	var (
		v                model.WebhookSubscription
		created, updated sql.NullInt64
		raw              sql.NullString
		doc              webhookDoc
	)
	if err := row.Scan(&v.Key, &v.ProjectKey, &v.Description, &v.Enabled, &v.Debug, &v.Domain,
		&created, &updated, &raw); err != nil {
		return v, err //nolint:wrapcheck // wrapped by the caller
	}
	v.Created, v.Updated = dialect.FromMicros(created), dialect.FromMicros(updated)
	err := dialect.FromJSON(raw, &doc)
	v.EventTypes, v.Criteria, v.Handlers = doc.EventTypes, doc.Criteria, doc.Handlers
	return v, err
}

func (w webhookStore) Create(ctx context.Context, v model.WebhookSubscription) error {
	args, err := webhookArgs(v)
	if err != nil {
		return err
	}
	return w.s.Tx(ctx, func(ctx context.Context) error {
		if _, err := w.s.Exec(
			ctx,
			"create webhook "+v.Key,
			dialect.Insert("webhooks", dialect.OpsCols(webhookCols)),
			args...); err != nil {
			return err
		}
		return w.putSecrets(ctx, v)
	})
}

func (w webhookStore) Get(ctx context.Context, key string) (model.WebhookSubscription, error) {
	v, err := scanWebhook(w.s.Q(ctx).QueryRowContext(ctx,
		w.s.Dialect().Rebind("SELECT "+webhookCols+" FROM webhooks WHERE key = ?"+w.s.LockClause(ctx)), key))
	if err != nil {
		return v, w.s.Wrap("get webhook "+key, err)
	}
	return v, w.fillSecrets(ctx, &v)
}

func (w webhookStore) Update(ctx context.Context, v model.WebhookSubscription) error {
	args, err := webhookArgs(v)
	if err != nil {
		return err
	}
	return w.s.Tx(ctx, func(ctx context.Context) error {
		if err := w.s.ExecOne(
			ctx,
			"update webhook "+v.Key,
			"UPDATE webhooks SET project_key = ?, description = ?, "+
				"enabled = ?, debug = ?, domain = ?, created_at = ?, updated_at = ?, doc = ? WHERE key = ?",
			append(args[1:], v.Key)...); err != nil {
			return err
		}
		return w.putSecrets(ctx, v)
	})
}

func (w webhookStore) Delete(ctx context.Context, key string) error {
	return w.s.Tx(ctx, func(ctx context.Context) error {
		// Updates and transaction-aware reads lock the parent before its secret
		// rows. Deletion follows that order without needing to unseal a secret.
		var existing string
		if err := w.s.Q(ctx).QueryRowContext(ctx, w.s.Dialect().Rebind(
			"SELECT key FROM webhooks WHERE key = ?"+w.s.LockClause(ctx)), key).Scan(&existing); err != nil {
			return w.s.Wrap("delete webhook "+key, err)
		}
		for _, q := range []string{
			"DELETE FROM webhook_secrets WHERE webhook_key = ?",
			"DELETE FROM webhook_deliveries WHERE webhook_key = ?",
		} {
			if _, err := w.s.Exec(ctx, "delete webhook "+key, q, key); err != nil {
				return err
			}
		}
		return w.s.ExecOne(ctx, "delete webhook "+key, "DELETE FROM webhooks WHERE key = ?", key)
	})
}

func (w webhookStore) List(
	ctx context.Context,
	f port.WebhookFilter,
) ([]model.WebhookSubscription, error) {
	where := []string{"1 = 1"}
	var args []any
	if f.Domain != "" {
		where, args = append(where, "domain = ?"), append(args, f.Domain)
	}
	if f.ProjectKey != "" {
		where, args = append(where, "project_key = ?"), append(args, f.ProjectKey)
	}
	if f.EnabledOnly {
		where, args = append(where, "enabled = ?"), append(args, true)
	}
	var out []model.WebhookSubscription
	err := w.s.Rows(ctx, "list webhooks", "SELECT "+webhookCols+" FROM webhooks WHERE "+
		strings.Join(where, " AND ")+" ORDER BY key"+w.s.LockClause(ctx), args, func(r *sql.Rows) error {
		v, err := scanWebhook(r)
		out = append(out, v)
		return err
	})
	if err != nil {
		return nil, err
	}
	for i := range out {
		if err := w.fillSecrets(ctx, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

const deliveryCols = "webhook_key, event_id, event_type, attempted_at, status, elapsed_ms, request, response, " +
	"domain, errors, event"

func (w webhookStore) AddDelivery(
	ctx context.Context,
	d model.WebhookDelivery,
) (model.WebhookDelivery, error) {
	errs, err := dialect.ToJSON(d.Errors)
	if err != nil {
		return model.WebhookDelivery{}, err
	}
	err = w.s.Tx(ctx, func(ctx context.Context) error {
		ok, err := w.s.Exists(
			ctx,
			"find webhook "+d.WebhookKey,
			"SELECT 1 FROM webhooks WHERE key = ?"+w.s.LockClause(ctx),
			d.WebhookKey,
		)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("webhook %s: %w", d.WebhookKey, kernel.ErrNotFound)
		}
		d.ID, err = w.s.InsertID(
			ctx,
			"add delivery",
			dialect.Insert("webhook_deliveries", dialect.OpsCols(deliveryCols)),
			d.WebhookKey,
			d.EventID,
			d.EventType,
			dialect.Micros(d.AttemptedAt),
			d.Status,
			dialect.Millis(d.Elapsed),
			dialect.RawJSON(d.Request),
			dialect.RawJSON(d.Response),
			d.Domain,
			errs,
			dialect.RawJSON(d.Event),
		)
		return err
	})
	if err != nil {
		return model.WebhookDelivery{}, err
	}
	d.ProjectKey = ""
	return kernel.Normalise(d), nil
}

func (w webhookStore) Deliveries(
	ctx context.Context,
	f port.DeliveryFilter,
) ([]model.WebhookDelivery, error) {
	where := []string{"1 = 1"}
	var args []any
	if f.WebhookKey != "" {
		where, args = append(where, "d.webhook_key = ?"), append(args, f.WebhookKey)
	}
	if !f.From.IsZero() {
		where, args = append(where, "d.attempted_at >= ?"), append(args, f.From.UnixMicro())
	}
	if !f.To.IsZero() {
		where, args = append(where, "d.attempted_at < ?"), append(args, f.To.UnixMicro())
	}
	if f.AfterID > 0 {
		where, args = append(where, "d.id > ?"), append(args, f.AfterID)
	}
	order := " ORDER BY COALESCE(d.attempted_at, 0) DESC, d.id DESC"
	if f.Oldest {
		order = " ORDER BY d.id"
	}
	cols := "d.id, d." + strings.ReplaceAll(deliveryCols, ", ", ", d.") + ", w.project_key"
	var out []model.WebhookDelivery
	err := w.s.Rows(
		ctx,
		"list deliveries",
		"SELECT "+cols+" FROM webhook_deliveries d JOIN webhooks w ON w.key = d.webhook_key WHERE "+
			strings.Join(where, " AND ")+order+" LIMIT ?",
		append(args, dialect.LimitOr(f.Limit)),
		func(r *sql.Rows) error {
			var (
				v                model.WebhookDelivery
				attempted        sql.NullInt64
				elapsed          int64
				req, resp, event sql.NullString
				errs             sql.NullString
			)
			err := r.Scan(
				&v.ID, &v.WebhookKey, &v.EventID, &v.EventType, &attempted, &v.Status, &elapsed,
				&req, &resp, &v.Domain, &errs, &event, &v.ProjectKey,
			)
			if err != nil {
				return err //nolint:wrapcheck // wrapped by Rows
			}
			v.AttemptedAt, v.Elapsed = dialect.FromMicros(attempted), dialect.FromMillis(elapsed)
			v.Request, v.Response, v.Event = dialect.FromRaw(req), dialect.FromRaw(resp), dialect.FromRaw(event)
			if err := dialect.FromJSON(errs, &v.Errors); err != nil {
				return err
			}
			out = append(out, v)
			return nil
		},
	)
	return out, err
}

func (w webhookStore) PruneDeliveries(ctx context.Context, before time.Time) (int64, error) {
	return w.s.Exec(
		ctx,
		"prune deliveries",
		"DELETE FROM webhook_deliveries WHERE attempted_at < ?",
		before.UnixMicro(),
	)
}

func (w webhookStore) TrimDeliveries(ctx context.Context, keep int) (int64, error) {
	// The derived table lets MySQL-like engines and both dialects here read
	// the cut-off from the table the statement deletes from.
	return w.s.Exec(ctx, "trim deliveries",
		"DELETE FROM webhook_deliveries WHERE id <= (SELECT id FROM (SELECT id FROM webhook_deliveries "+
			"ORDER BY id DESC LIMIT 1 OFFSET ?) AS cut)", keep)
}

const pendingCols = "webhook_key, delivery_key, event_id, created_at, started_at, attempts, errors, event"

func (w webhookStore) AddPending(ctx context.Context, p model.PendingDelivery) (bool, error) {
	errs, err := dialect.ToJSON(p.Errors)
	if err != nil {
		return false, err
	}
	var added bool
	err = w.s.Tx(ctx, func(ctx context.Context) error {
		ok, err := w.s.Exists(ctx, "find webhook "+p.WebhookKey,
			"SELECT 1 FROM webhooks WHERE key = ?"+w.s.LockClause(ctx), p.WebhookKey)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("webhook %s: %w", p.WebhookKey, kernel.ErrNotFound)
		}
		n, err := w.s.Exec(ctx, "add pending delivery "+p.WebhookKey,
			dialect.InsertIgnore("webhook_pending", dialect.OpsCols(pendingCols), []string{"webhook_key", "delivery_key"}),
			p.WebhookKey, p.DeliveryKey, p.EventID, dialect.Micros(p.Created), dialect.Micros(p.Started),
			p.Attempts, errs, dialect.RawJSON(p.Event))
		added = n == 1
		return err
	})
	return added, err
}

func (w webhookStore) NextPending(ctx context.Context, webhookKey string) (model.PendingDelivery, error) {
	var (
		p                model.PendingDelivery
		created, started sql.NullInt64
		errs, event      sql.NullString
	)
	err := w.s.Q(ctx).QueryRowContext(ctx, w.s.Dialect().Rebind(
		"SELECT id, "+pendingCols+" FROM webhook_pending WHERE webhook_key = ? ORDER BY id LIMIT 1"),
		webhookKey).Scan(&p.ID, &p.WebhookKey, &p.DeliveryKey, &p.EventID, &created, &started, &p.Attempts, &errs, &event)
	if err != nil {
		return model.PendingDelivery{}, w.s.Wrap("next pending delivery "+webhookKey, err)
	}
	p.Created, p.Started, p.Event = dialect.FromMicros(created), dialect.FromMicros(started), dialect.FromRaw(event)
	return p, dialect.FromJSON(errs, &p.Errors)
}

func (w webhookStore) UpdatePending(ctx context.Context, p model.PendingDelivery) error {
	errs, err := dialect.ToJSON(p.Errors)
	if err != nil {
		return err
	}
	return w.s.ExecOne(ctx, "update pending delivery",
		"UPDATE webhook_pending SET started_at = ?, attempts = ?, errors = ? WHERE id = ?",
		dialect.Micros(p.Started), p.Attempts, errs, p.ID)
}

func (w webhookStore) DeletePending(ctx context.Context, id int64) error {
	return w.s.ExecOne(ctx, "delete pending delivery", "DELETE FROM webhook_pending WHERE id = ?", id)
}
