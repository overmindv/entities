package repository

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	pg "github.com/go-jet/jet/v2/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	db "github.com/overmindv/entities/internal/adapter/postgres"
	"github.com/overmindv/entities/internal/adapter/postgres/generated/table"
	"github.com/overmindv/entities/internal/apperror"
	"github.com/overmindv/entities/internal/domain"
)

var (
	goalTemplates = table.ProgramGoalTemplates.FromSchema("")
	goalVersions  = table.ProgramGoalTemplateVersions.FromSchema("")
	goalTargets   = table.ProgramGoalTemplateTargets.FromSchema("")
)

func selectGoalTemplate() pg.SelectStatement {
	t, v, g := goalTemplates, goalVersions, goalTargets
	target := pg.Func("jsonb_build_object", pg.Text("topic_id"), g.TopicID, pg.Text("target_score_bps"), g.TargetScoreBps)
	// В Jet нет ORDER BY внутри аргументов jsonb_agg.
	ordered := pg.CustomExpression(target, pg.Token("ORDER BY"), g.Position)
	targets := g.SELECT(pg.Func("jsonb_agg", ordered)).
		WHERE(g.TemplateID.EQ(v.TemplateID).AND(g.Version.EQ(v.Version)))

	return t.INNER_JOIN(v, v.TemplateID.EQ(t.ID)).
		SELECT(pg.CAST(t.ID).AS_TEXT(), pg.CAST(t.ProgramID).AS_TEXT(), v.Version, v.CatalogRevision,
			v.PublishedAt, v.Title, v.Description, targets)
}

func (r *Postgres) PublishGoalTemplate(ctx context.Context, programID, templateID, actorID string, version int64, input domain.GoalTemplateInput) (domain.GoalTemplateVersion, bool, error) {
	var result domain.GoalTemplateVersion
	var created bool
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{
		IsoLevel: pgx.RepeatableRead,
	}, func(tx pgx.Tx) error {
		var publishErr error
		result, created, publishErr = publishGoalTemplate(ctx, tx, programID, templateID, actorID, version, input)

		return publishErr
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && (pgErr.Code == "40001" || pgErr.ConstraintName == "program_goal_templates_pkey") {
			err = goalTemplateConflict()
		}

		return domain.GoalTemplateVersion{}, false, err
	}

	return result, created, nil
}

func publishGoalTemplate(ctx context.Context, tx pgx.Tx, programID, templateID, actorID string, version int64, input domain.GoalTemplateInput) (domain.GoalTemplateVersion, bool, error) {
	var owner string
	var latest int64
	t := goalTemplates
	lock := t.SELECT(pg.CAST(t.ProgramID).AS_TEXT(), t.LatestVersion).
		WHERE(t.ID.EQ(db.UUID(templateID))).FOR(pg.UPDATE())
	err := db.QueryRow(ctx, tx, lock).Scan(&owner, &latest)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return domain.GoalTemplateVersion{}, false, err
	case owner != programID:
		return domain.GoalTemplateVersion{}, false, goalTemplateConflict()
	case version <= latest:
		saved, readErr := readGoalTemplate(ctx, tx, templateID, version)
		if readErr != nil {
			return domain.GoalTemplateVersion{}, false, readErr
		}
		if saved.Title != input.Title || saved.Description != input.Description || !slices.Equal(saved.TargetTopics, input.TargetTopics) {
			return domain.GoalTemplateVersion{}, false, goalTemplateConflict()
		}

		return saved, false, nil
	}
	if version-1 != latest {
		return domain.GoalTemplateVersion{}, false, goalTemplateConflict()
	}

	topicIDs := make([]string, len(input.TargetTopics))
	for i, target := range input.TargetTopics {
		topicIDs[i] = target.TopicID
	}
	if validateErr := validateGoalTemplateGraph(ctx, tx, programID, topicIDs); validateErr != nil {
		return domain.GoalTemplateVersion{}, false, validateErr
	}
	revision, err := lockGoalTemplateRevision(ctx, tx)
	if err != nil {
		return domain.GoalTemplateVersion{}, false, err
	}

	var head pg.Statement
	if latest == 0 {
		head = t.INSERT(t.ID, t.ProgramID, t.LatestVersion).VALUES(templateID, programID, version)
	} else {
		head = t.UPDATE(t.LatestVersion).SET(version).WHERE(t.ID.EQ(db.UUID(templateID)))
	}
	_, err = db.Exec(ctx, tx, head)
	if err != nil {
		return domain.GoalTemplateVersion{}, false, err
	}

	result := domain.GoalTemplateVersion{
		ID:                templateID,
		ProgramID:         programID,
		Version:           version,
		CatalogRevision:   revision,
		GoalTemplateInput: input,
	}
	v := goalVersions
	insertVersion := v.INSERT(v.TemplateID, v.Version, v.Title, v.Description, v.CatalogRevision, v.PublishedBy).
		VALUES(templateID, version, input.Title, input.Description, revision, actorID).RETURNING(v.PublishedAt)
	if insertErr := db.QueryRow(ctx, tx, insertVersion).Scan(&result.PublishedAt); insertErr != nil {
		return domain.GoalTemplateVersion{}, false, insertErr
	}
	if len(input.TargetTopics) != 0 {
		g := goalTargets
		insertTargets := g.INSERT(g.TemplateID, g.Version, g.TopicID, g.Position, g.TargetScoreBps)
		for position, target := range input.TargetTopics {
			insertTargets.VALUES(templateID, version, target.TopicID, position, target.TargetScoreBPS)
		}
		if _, insertErr := db.Exec(ctx, tx, insertTargets); insertErr != nil {
			return domain.GoalTemplateVersion{}, false, insertErr
		}
	}

	return result, true, nil
}

func lockGoalTemplateRevision(ctx context.Context, tx pgx.Tx) (int64, error) {
	var revision int64
	// Каталог обновляет ревизию перед коммитом. Repeatable Read не пропустит смену ревизии.
	clock := table.CatalogClock.FromSchema("")
	statement := clock.SELECT(clock.Revision).WHERE(clock.Singleton).FOR(pg.SHARE())
	err := db.QueryRow(ctx, tx, statement).Scan(&revision)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "40001" {
		return 0, apperror.New(apperror.GoalTemplateCatalogMoved, "каталог изменился, повторите публикацию", http.StatusConflict)
	}

	return revision, err
}

func goalTemplateConflict() error {
	return apperror.New(apperror.GoalTemplateConflict, "конфликт версии шаблона цели", http.StatusConflict)
}

func (r *Postgres) GoalTemplateVersion(ctx context.Context, id string, version int64) (domain.GoalTemplateVersion, error) {
	return readGoalTemplate(ctx, r.pool, id, version)
}

func readGoalTemplate(ctx context.Context, queries db.RowQuerier, id string, version int64) (domain.GoalTemplateVersion, error) {
	statement := selectGoalTemplate().WHERE(goalTemplates.ID.EQ(db.UUID(id)).AND(goalVersions.Version.EQ(pg.Int64(version))))
	result, err := scanGoalTemplate(db.QueryRow(ctx, queries, statement))

	return result, translateNotFound(err, apperror.GoalTemplateNotFound)
}

func (r *Postgres) ListGoalTemplates(ctx context.Context, programID, after string, limit int) (domain.GoalTemplatePage, error) {
	t, v := goalTemplates, goalVersions
	program := db.UUID(programID)
	visible := pg.EXISTS(publicPrograms.SELECT(pg.Int32(1)).WHERE(programs.ID.EQ(program)))
	statement := selectGoalTemplate().
		WHERE(t.ProgramID.EQ(program).AND(t.ID.GT(db.UUID(after))).AND(v.Version.EQ(t.LatestVersion)).AND(visible)).
		ORDER_BY(t.ID.ASC()).LIMIT(int64(limit + 1))
	rows, err := db.Query(ctx, r.pool, statement)
	if err != nil {
		return domain.GoalTemplatePage{}, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.GoalTemplateVersion, error) {
		return scanGoalTemplate(row)
	})
	if err != nil {
		return domain.GoalTemplatePage{}, fmt.Errorf("read goal templates: %w", err)
	}
	page := domain.GoalTemplatePage{
		Items: items,
	}
	if len(items) > limit {
		page.Items = items[:limit]
		page.NextCursor = items[limit-1].ID
	}

	return page, nil
}

func scanGoalTemplate(row scanner) (domain.GoalTemplateVersion, error) {
	var item domain.GoalTemplateVersion
	err := row.Scan(&item.ID, &item.ProgramID, &item.Version, &item.CatalogRevision, &item.PublishedAt,
		&item.Title, &item.Description, &item.TargetTopics)

	return item, err
}
