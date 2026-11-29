package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"time"

	pg "github.com/go-jet/jet/v2/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
	db "github.com/overmindv/entities/internal/adapter/postgres"
	"github.com/overmindv/entities/internal/adapter/postgres/generated/table"
	"github.com/overmindv/parker"
	"github.com/prometheus/client_golang/prometheus"
)

// catalogEnvelope разделяет данные для ленты и внутренний граф каталога.
type catalogEnvelope struct {
	EventType        string          `json:"event_type"`
	OccurredAt       time.Time       `json:"occurred_at"`
	ActorUserID      string          `json:"actor_user_id"`
	AggregateType    string          `json:"aggregate_type"`
	AggregateID      string          `json:"aggregate_id"`
	Payload          json.RawMessage `json:"payload"`
	EventID          string          `json:"event_id"`
	CatalogRevision  *int64          `json:"catalog_revision,omitempty"`
	AggregateVersion *int64          `json:"aggregate_version,omitempty"`
	GraphChange      json.RawMessage `json:"graph_change,omitempty"`
	FeedVisibility   json.RawMessage `json:"feed_visibility,omitempty"`
}

// CatalogOutbox публикует события из таблицы outbox_events.
type CatalogOutbox struct {
	pool            *pgxpool.Pool
	topic           string
	publishFailures prometheus.Counter
}

// NewCatalogOutbox создаёт outbox-адаптер каталога на переданном пуле.
func NewCatalogOutbox(pool *pgxpool.Pool, topic string) *CatalogOutbox {
	return &CatalogOutbox{
		pool:  pool,
		topic: topic,
		publishFailures: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "entities_outbox_publish_failures_total",
			Help: "Catalog events not acknowledged by the producer in the current process.",
		}),
	}
}

var _ parker.Outbox = (*CatalogOutbox)(nil) // гарантирует реализацию контракта parker

var ErrClaimLost = errors.New("catalog outbox claim lost")

var events = table.OutboxEvents.FromSchema("")

const claimLeaseSeconds = 30

var hiddenPayload = pg.CAST(pg.Text(`{"status":"hidden"}`)).AS("jsonb")

func catalogUpdates(eventType, aggregateType pg.StringExpression) pg.BoolExpression {
	prefix := pg.Text("catalog.").CONCAT(aggregateType)

	return eventType.IN(prefix.CONCAT(pg.Text(".created")), prefix.CONCAT(pg.Text(".updated")))
}

func jsonText(column pg.StringExpression, key string) pg.StringExpression {
	return pg.StringExp(pg.BinaryOperator(column, pg.Text(key), "->>"))
}

func visibleFlag(visibility pg.StringExpression) pg.BoolExpression {
	return pg.CAST(jsonText(visibility, "visible")).AS_BOOL()
}

func catalogCardPayload(payload pg.StringExpression, visible pg.BoolExpression) pg.Expression {
	card := pg.Func("jsonb_build_object",
		pg.Text("name"), pg.LEFT(jsonText(payload, "name"), pg.Int32(256)),
		pg.Text("title"), pg.LEFT(jsonText(payload, "title"), pg.Int32(256)),
		pg.Text("status"), jsonText(payload, "status"))

	return pg.CASE().WHEN(visible).THEN(pg.Func("jsonb_strip_nulls", card)).ELSE(hiddenPayload)
}

func catalogActivityType(eventType, aggregateType string, visible bool) string {
	prefix := "catalog." + aggregateType + "."
	if !visible && (eventType == prefix+"created" || eventType == prefix+"updated") {
		return prefix + "unpublished"
	}

	return eventType
}

// FetchPending закрепляет готовые записи; отправка не удерживает транзакцию.
func (o *CatalogOutbox) FetchPending(ctx context.Context, limit int) ([]parker.OutboxRecord, error) {
	if limit <= 0 {
		return nil, nil
	}
	limit = min(100, limit)
	rows, err := db.Query(ctx, o.pool, claimPending(limit))
	if err != nil {
		return nil, fmt.Errorf("catalog outbox fetch: %w", err)
	}
	defer rows.Close()

	records := make([]parker.OutboxRecord, 0, limit)
	for rows.Next() {
		var (
			id               string
			eventType        string
			occurredAt       time.Time
			actorUserID      string
			aggregateType    string
			aggregateID      string
			payload          []byte
			catalogRevision  *int64
			aggregateVersion *int64
			graphChange      []byte
			feedVisibility   []byte
			public           bool
			rec              parker.OutboxRecord
		)
		if err := rows.Scan(&id, &eventType, &occurredAt, &actorUserID, &aggregateType, &aggregateID, &payload,
			&catalogRevision, &aggregateVersion, &graphChange, &feedVisibility, &public,
			&rec.ClaimToken, &rec.LeaseUntil, &rec.Attempts); err != nil {
			return nil, fmt.Errorf("catalog outbox scan: %w", err)
		}

		envelope, err := json.Marshal(catalogEnvelope{
			EventType:        catalogActivityType(eventType, aggregateType, public),
			OccurredAt:       occurredAt,
			ActorUserID:      actorUserID,
			AggregateType:    aggregateType,
			AggregateID:      aggregateID,
			Payload:          payload,
			EventID:          id,
			CatalogRevision:  catalogRevision,
			AggregateVersion: aggregateVersion,
			GraphChange:      graphChange,
			FeedVisibility:   feedVisibility,
		})
		if err != nil {
			return nil, fmt.Errorf("catalog outbox marshal: %w", err)
		}

		rec.ID, rec.Topic, rec.Key, rec.Value = id, o.topic, aggregateID, envelope
		records = append(records, rec)
	}

	return records, rows.Err()
}

func claimPending(limit int) pg.Statement {
	t := events
	now := db.StatementTime()
	dueAt := pg.TimestampzExp(pg.COALESCE(t.LeaseUntil, t.NextAttemptAt))
	due := pg.CTE("due").AS(t.SELECT(t.ID).
		WHERE(t.PublishedAt.IS_NULL().AND(dueAt.LT_EQ(now))).
		ORDER_BY(dueAt.ASC(), t.OccurredAt.ASC(), t.ID.ASC()).LIMIT(int64(limit)).
		FOR(pg.UPDATE().SKIP_LOCKED()))

	e := t.AS("e")
	claim := e.UPDATE(e.ClaimToken, e.LeaseUntil).
		SET(pg.Func("gen_random_uuid"), now.ADD(pg.INTERVAL(claimLeaseSeconds, pg.SECOND))).
		FROM(due).WHERE(e.ID.EQ(t.ID.From(due))).RETURNING(
		e.ID, e.EventType, e.OccurredAt, e.ActorUserID, e.AggregateType, e.AggregateID, e.Payload,
		e.CatalogRevision, e.AggregateVersion, e.GraphChange, e.FeedVisibility, e.ClaimToken, e.LeaseUntil, e.Attempts)
	claimed := pg.CTE("claimed").AS(claim)
	payload, visibility := e.Payload.From(claimed), e.FeedVisibility.From(claimed)
	visible := visibleFlag(visibility)
	eventType, aggregateType := e.EventType.From(claimed), e.AggregateType.From(claimed)
	safePayload := pg.CASE().WHEN(catalogUpdates(eventType, aggregateType)).
		THEN(catalogCardPayload(payload, visible)).ELSE(payload)
	reply := claimed.SELECT(pg.CAST(e.ID.From(claimed)).AS_TEXT(), eventType, e.OccurredAt.From(claimed),
		pg.CAST(e.ActorUserID.From(claimed)).AS_TEXT(), aggregateType, pg.CAST(e.AggregateID.From(claimed)).AS_TEXT(),
		safePayload, e.CatalogRevision.From(claimed), e.AggregateVersion.From(claimed), e.GraphChange.From(claimed),
		visibility, pg.COALESCE(visible, pg.Bool(false)), pg.CAST(e.ClaimToken.From(claimed)).AS_TEXT(),
		e.LeaseUntil.From(claimed), e.Attempts.From(claimed)).
		ORDER_BY(e.OccurredAt.From(claimed).ASC(), e.ID.From(claimed).ASC())

	return pg.WITH(due, claimed)(reply)
}

// MarkSent оставлен для интерфейса Parker; запись подтверждается только с токеном.
func (o *CatalogOutbox) MarkSent(ctx context.Context, ids []string) error {
	if len(ids) != 0 {
		return ErrClaimLost
	}

	return nil
}

func (o *CatalogOutbox) MarkClaimSent(ctx context.Context, rec parker.OutboxRecord) error {
	return o.finishClaim(ctx, rec, true, 0)
}

func (o *CatalogOutbox) MarkClaimFailed(ctx context.Context, rec parker.OutboxRecord) error {
	o.publishFailures.Inc()

	base := retryDelay(rec.Attempts)
	slot := time.Duration(crc32.ChecksumIEEE([]byte(rec.ID)) % 64)
	delay := base + base*slot/64

	return o.finishClaim(ctx, rec, false, delay)
}

func retryDelay(attempts int) time.Duration {
	return time.Second * time.Duration(1<<max(0, min(attempts, 7)))
}

func (o *CatalogOutbox) finishClaim(ctx context.Context, rec parker.OutboxRecord, sent bool, retry time.Duration) error {
	if rec.ClaimToken == "" {
		return ErrClaimLost
	}
	t := events
	now := db.StatementTime()
	published := pg.NULL
	var next pg.Expression = now.ADD(pg.INTERVAL(1, pg.MICROSECOND).MUL(pg.Int64(retry.Microseconds())))
	if sent {
		published, next = now, t.NextAttemptAt
	}
	statement := t.UPDATE(t.Attempts, t.ClaimToken, t.LeaseUntil, t.PublishedAt, t.NextAttemptAt).
		SET(t.Attempts.ADD(pg.Int32(1)), pg.NULL, pg.NULL, published, next).
		WHERE(t.ID.EQ(db.UUID(rec.ID)).AND(t.ClaimToken.EQ(db.UUID(rec.ClaimToken))).
			AND(t.LeaseUntil.GT(now)).AND(t.PublishedAt.IS_NULL()))
	tag, err := db.Exec(ctx, o.pool, statement)
	if err != nil {
		return fmt.Errorf("catalog outbox finish claim: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrClaimLost
	}

	return nil
}
