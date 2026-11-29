package repository

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	pg "github.com/go-jet/jet/v2/postgres"
	"github.com/jackc/pgx/v5"
	db "github.com/overmindv/entities/internal/adapter/postgres"
	"github.com/overmindv/entities/internal/adapter/postgres/generated/table"
	"github.com/overmindv/entities/internal/domain"
)

var logoIntents = table.UniversityLogoIntents.FromSchema("")

func putLogoBinding(ctx context.Context, tx pgx.Tx, id string, fileID *string, actorID string) error {
	t := logoIntents
	now := db.StatementTime()
	statement := t.INSERT(t.ID, t.FileID, t.ActorUserID, t.Version).VALUES(id, fileID, actorID, 1).
		ON_CONFLICT(t.ID).DO_UPDATE(pg.SET(
		t.FileID.SET(t.EXCLUDED.FileID), t.ActorUserID.SET(t.EXCLUDED.ActorUserID),
		t.Version.SET(t.Version.ADD(pg.Int64(1))), t.Attempts.SET(pg.Int32(0)),
		t.NextAttemptAt.SET(now), t.ClaimToken.SET(pg.StringExp(pg.NULL)), t.LeaseUntil.SET(pg.TimestampzExp(pg.NULL)),
		t.AppliedAt.SET(pg.TimestampzExp(pg.NULL)), t.UpdatedAt.SET(now),
	))
	_, err := db.Exec(ctx, tx, statement)
	if err != nil {
		return fmt.Errorf("queue university logo binding: %w", err)
	}

	return nil
}

func (r *Postgres) ClaimLogoBinding(ctx context.Context) (domain.LogoBindingIntent, bool, error) {
	return r.claimLogoBinding(ctx, false)
}

func (r *Postgres) ClaimLogoReconciliation(ctx context.Context) (domain.LogoBindingIntent, bool, error) {
	return r.claimLogoBinding(ctx, true)
}

func (r *Postgres) claimLogoBinding(ctx context.Context, applied bool) (domain.LogoBindingIntent, bool, error) {
	var intent domain.LogoBindingIntent
	t := logoIntents
	now := db.StatementTime()
	due := pg.TimestampzExp(pg.COALESCE(t.LeaseUntil, t.NextAttemptAt))
	ready := pg.CTE("ready").AS(t.SELECT(t.ID).
		WHERE(t.AppliedAt.IS_NOT_NULL().EQ(pg.Bool(applied)).AND(due.LT_EQ(now))).
		ORDER_BY(due.ASC(), t.ID.ASC()).LIMIT(1).FOR(pg.UPDATE().SKIP_LOCKED()))
	i := t.AS("intent")
	claim := i.UPDATE(i.ClaimToken, i.LeaseUntil, i.UpdatedAt).
		SET(pg.Func("gen_random_uuid"), now.ADD(pg.INTERVAL(30, pg.SECOND)), now).
		FROM(ready).WHERE(i.ID.EQ(t.ID.From(ready))).
		RETURNING(pg.CAST(i.ID).AS_TEXT(), pg.CAST(i.FileID).AS_TEXT(), pg.CAST(i.ActorUserID).AS_TEXT(),
			i.Version, pg.CAST(i.ClaimToken).AS_TEXT(), i.Attempts)
	err := db.QueryRow(ctx, r.pool, pg.WITH(ready)(claim)).Scan(
		&intent.UniversityID, &intent.FileID, &intent.ActorID,
		&intent.Version, &intent.ClaimToken, &intent.Attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.LogoBindingIntent{}, false, nil
	}
	if err != nil {
		return domain.LogoBindingIntent{}, false, fmt.Errorf("claim university logo binding: %w", err)
	}

	return intent, true, nil
}

func (r *Postgres) CompleteLogoBinding(ctx context.Context, intent domain.LogoBindingIntent) (bool, error) {
	t := logoIntents
	now := db.StatementTime()
	delay := pg.IntervalExp(pg.CASE().WHEN(t.AppliedAt.IS_NULL()).
		THEN(pg.INTERVAL(1, pg.MINUTE)).ELSE(pg.INTERVAL(24, pg.HOUR)))
	statement := t.UPDATE(t.AppliedAt, t.NextAttemptAt, t.Attempts, t.ClaimToken, t.LeaseUntil, t.UpdatedAt).
		SET(now, now.ADD(delay), 0, pg.NULL, pg.NULL, now).
		WHERE(matchLogoClaim(intent))
	tag, err := db.Exec(ctx, r.pool, statement)
	if err != nil {
		return false, fmt.Errorf("complete university logo binding: %w", err)
	}

	return tag.RowsAffected() == 1, nil
}

func (r *Postgres) RepairLogoBinding(ctx context.Context, intent domain.LogoBindingIntent, observedVersion int64) (bool, error) {
	if observedVersion < 0 || max(intent.Version, observedVersion) == math.MaxInt64 {
		return false, errors.New("invalid media logo binding version")
	}
	t := logoIntents
	now := db.StatementTime()
	version := pg.IntExp(pg.GREATEST(t.Version, pg.Int64(observedVersion))).ADD(pg.Int64(1))
	statement := t.UPDATE(t.Version, t.Attempts, t.NextAttemptAt, t.ClaimToken, t.LeaseUntil, t.AppliedAt, t.UpdatedAt).
		SET(version, 0, now, pg.NULL, pg.NULL, pg.NULL, now).
		WHERE(matchLogoClaim(intent))
	tag, err := db.Exec(ctx, r.pool, statement)
	if err != nil {
		return false, fmt.Errorf("queue repaired university logo binding: %w", err)
	}

	return tag.RowsAffected() == 1, nil
}

func (r *Postgres) RetryLogoBinding(ctx context.Context, intent domain.LogoBindingIntent, delay time.Duration) (bool, error) {
	t := logoIntents
	now := db.StatementTime()
	attempts := pg.LEAST(t.Attempts.ADD(pg.Int32(1)), pg.Int32(30))
	backoff := pg.INTERVAL(1, pg.MILLISECOND).MUL(pg.Int64(delay.Milliseconds()))
	statement := t.UPDATE(t.Attempts, t.NextAttemptAt, t.ClaimToken, t.LeaseUntil, t.UpdatedAt).
		SET(attempts, now.ADD(backoff), pg.NULL, pg.NULL, now).
		WHERE(matchLogoClaim(intent))
	tag, err := db.Exec(ctx, r.pool, statement)
	if err != nil {
		return false, fmt.Errorf("retry university logo binding: %w", err)
	}

	return tag.RowsAffected() == 1, nil
}

func matchLogoClaim(intent domain.LogoBindingIntent) pg.BoolExpression {
	t := logoIntents

	return t.ID.EQ(db.UUID(intent.UniversityID)).AND(t.Version.EQ(pg.Int64(intent.Version))).
		AND(t.ClaimToken.EQ(db.UUID(intent.ClaimToken)))
}
