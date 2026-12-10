package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	pg "github.com/go-jet/jet/v2/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	db "github.com/overmindv/entities/internal/adapter/postgres"
	"github.com/overmindv/entities/internal/adapter/postgres/generated/table"
	"github.com/overmindv/entities/internal/apperror"
	"github.com/overmindv/entities/internal/domain"
)

func writeCatalog[T any](ctx context.Context, pool *pgxpool.Pool, write func(pgx.Tx) (T, error)) (T, error) {
	var result T
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{
		IsoLevel: pgx.ReadCommitted,
	}, func(tx pgx.Tx) error {
		var err error
		result, err = write(tx)

		return err
	})
	if err != nil {
		var zero T

		return zero, err
	}

	return result, nil
}

func insertCatalogEvent(ctx context.Context, tx pgx.Tx, eventType, aggregateType, aggregateID, actorID string, payload any) error {
	return insertCatalogEventWithReset(ctx, tx, eventType, aggregateType, aggregateID, actorID, payload, false)
}

func insertCatalogEventWithReset(ctx context.Context, tx pgx.Tx, eventType, aggregateType, aggregateID, actorID string, payload any, reset bool) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode catalog event: %w", err)
	}
	t := table.OutboxEvents.FromSchema("")
	var visibility any
	if reset {
		visibility = `{"scope_reset":true}`
	}
	statement := t.INSERT(t.EventType, t.ActorUserID, t.AggregateID, t.AggregateType, t.Payload, t.FeedVisibility).
		VALUES(eventType, actorID, aggregateID, aggregateType, data, visibility)
	_, err = db.Exec(ctx, tx, statement)
	if err != nil {
		return fmt.Errorf("insert catalog event: %w", err)
	}

	return nil
}

func catalogScopeLock(prefix string, courseID pg.StringExpression) pg.Expression {
	scope := pg.StringExp(pg.COALESCE(pg.CAST(courseID).AS_TEXT(), pg.Text("backlog")))

	return pg.Func("pg_advisory_xact_lock", pg.Func("hashtextextended", pg.Text(prefix).CONCAT(scope), pg.Int64(0)))
}

func lockPrerequisiteGraph(ctx context.Context, tx pgx.Tx, topicID string) (*string, error) {
	t := topics
	statement := t.SELECT(t.CourseID, catalogScopeLock("entities:prerequisites:", t.CourseID)).WHERE(t.ID.EQ(db.UUID(topicID)))
	var courseID *string
	err := db.QueryRow(ctx, tx, statement).Scan(&courseID, nil)

	return courseID, err
}

func checkPrerequisite(ctx context.Context, tx pgx.Tx, item domain.TopicPrerequisite, courseID *string) error {
	var count int
	var sameCourse bool
	// Берем новый снимок после ожидания блокировки и удерживаем обе темы до записи связи.
	t := topics
	endpoints := pg.CTE("endpoints").AS(t.SELECT(t.ID, t.CourseID).
		WHERE(t.ID.IN(db.UUID(item.TopicID), db.UUID(item.PrerequisiteTopicID)).AND(t.DeletedAt.IS_NULL())).
		ORDER_BY(t.ID.ASC()).FOR(pg.SHARE()))
	courseMatches := pg.BoolExp(pg.BinaryOperator(t.CourseID.From(endpoints), db.UUID(courseID), "IS NOT DISTINCT FROM"))
	checkEndpoints := pg.WITH(endpoints)(endpoints.SELECT(pg.COUNT(pg.STAR), pg.COALESCE(pg.BOOL_AND(courseMatches), pg.Bool(false))))
	if err := db.QueryRow(ctx, tx, checkEndpoints).Scan(&count, &sameCourse); err != nil {
		return err
	}
	if count != 2 {
		return translateNotFound(pgx.ErrNoRows, apperror.TopicNotFound)
	}
	if !sameCourse {
		return apperror.New(apperror.InvalidTopicPrerequisite, "темы должны принадлежать одному курсу", http.StatusUnprocessableEntity)
	}
	var cycle bool
	// OFFSET сохраняет поиск по индексу для каждой посещенной темы.
	edge := prerequisites
	id := pg.StringColumn("id")
	graph := pg.CTE("graph", id)
	children := pg.LATERAL(edge.SELECT(edge.PrerequisiteTopicID).
		WHERE(edge.TopicID.EQ(id)).OFFSET(0)).AS("children")
	graph.AS(edge.SELECT(edge.PrerequisiteTopicID).WHERE(edge.TopicID.EQ(db.UUID(item.PrerequisiteTopicID))).
		UNION(graph.CROSS_JOIN(children).SELECT(edge.PrerequisiteTopicID.From(children))))
	checkCycle := pg.WITH_RECURSIVE(graph)(pg.SELECT(pg.EXISTS(graph.SELECT(pg.Int32(1)).WHERE(id.EQ(db.UUID(item.TopicID))))))
	if err := db.QueryRow(ctx, tx, checkCycle).Scan(&cycle); err != nil {
		return err
	}
	if cycle {
		return apperror.New(apperror.TopicPrerequisiteCycle, "обнаружен цикл пререквизитов", http.StatusConflict)
	}

	return nil
}

func checkTopicMove(ctx context.Context, tx pgx.Tx, topicID *string, parentID string, courseID *string) error {
	var root, cycle, invalidParent bool
	t := topics
	p := topics.AS("parent")
	ancestors := pg.CTE("ancestors")
	first := t.SELECT(t.ID, t.ParentTopicID, t.CourseID, t.DeletedAt).WHERE(t.ID.EQ(db.UUID(parentID)))
	next := ancestors.INNER_JOIN(p, p.ID.EQ(t.ParentTopicID.From(ancestors))).SELECT(p.ID, p.ParentTopicID, p.CourseID, p.DeletedAt)
	ancestors.AS(first.UNION(next))

	check := ancestors.SELECT(pg.Int32(1))
	differentCourse := pg.BoolExp(pg.BinaryOperator(t.CourseID.From(ancestors), db.UUID(courseID), "IS DISTINCT FROM"))
	hasRoot := pg.EXISTS(ancestors.SELECT(pg.Int32(1)).WHERE(t.ParentTopicID.From(ancestors).IS_NULL()))
	hasCycle := pg.EXISTS(ancestors.SELECT(pg.Int32(1)).WHERE(t.ID.From(ancestors).EQ(db.UUID(topicID))))
	invalid := pg.NOT(pg.EXISTS(check)).OR(pg.EXISTS(ancestors.SELECT(pg.Int32(1)).
		WHERE(t.DeletedAt.From(ancestors).IS_NOT_NULL().OR(differentCourse))))
	statement := pg.WITH_RECURSIVE(ancestors)(pg.SELECT(hasRoot, hasCycle, invalid))
	if err := db.QueryRow(ctx, tx, statement).Scan(&root, &cycle, &invalidParent); err != nil {
		return err
	}
	if invalidParent {
		return apperror.New(apperror.InvalidParentTopic, "родительская тема недоступна в этом курсе", 422)
	}
	if cycle || !root {
		return apperror.New(apperror.TopicHierarchyCycle, "обнаружен цикл иерархии тем", 409)
	}

	return nil
}

// lockTopicTrees берёт курс и назначение в одинаковом порядке для встречных переносов.
func lockTopicTrees(ctx context.Context, tx pgx.Tx, previous, next *string) error {
	if previous != nil && (next == nil || *previous > *next) {
		previous, next = next, previous
	}
	if _, err := db.Exec(ctx, tx, pg.SELECT(catalogScopeLock("entities:topic-tree:", db.UUID(previous)))); err != nil {
		return err
	}
	if !sameOptionalString(previous, next) {
		_, err := db.Exec(ctx, tx, pg.SELECT(catalogScopeLock("entities:topic-tree:", db.UUID(next))))

		return err
	}

	return nil
}

func lockTopicForUpdate(ctx context.Context, tx pgx.Tx, current pg.BoolExpression, destination *string, keepCourse bool) (*string, *string, error) {
	t := topics
	var oldCourse *string
	if err := db.QueryRow(ctx, tx, t.SELECT(t.CourseID).WHERE(current)).Scan(&oldCourse); err != nil {
		return nil, nil, translateNotFound(err, apperror.TopicNotFound)
	}
	if keepCourse {
		destination = oldCourse
	}
	if err := lockTopicTrees(ctx, tx, oldCourse, destination); err != nil {
		return nil, nil, err
	}
	var course, parent *string
	if err := db.QueryRow(ctx, tx, t.SELECT(t.CourseID, t.ParentTopicID).WHERE(current).FOR(pg.UPDATE())).Scan(&course, &parent); err != nil {
		return nil, nil, translateNotFound(err, apperror.TopicNotFound)
	}
	if !sameOptionalString(oldCourse, course) {
		return nil, nil, apperror.New(apperror.ValidationError, "курс темы изменился, откройте тему заново", http.StatusConflict)
	}

	return course, parent, nil
}

func checkTopicCourseChange(ctx context.Context, tx pgx.Tx, topicID string, courseID *string) error {
	if courseID != nil {
		c := courses
		var id string
		err := db.QueryRow(ctx, tx, c.SELECT(c.ID).WHERE(c.ID.EQ(db.UUID(courseID)).AND(c.DeletedAt.IS_NULL())).FOR(pg.SHARE())).Scan(&id)
		if err != nil {
			return translateNotFound(err, apperror.CourseNotFound)
		}
	}
	t, p := topics, prerequisites
	id := db.UUID(topicID)
	children := pg.EXISTS(t.SELECT(pg.Int32(1)).WHERE(t.ParentTopicID.EQ(id).AND(t.DeletedAt.IS_NULL())))
	linked := pg.EXISTS(p.SELECT(pg.Int32(1)).WHERE(p.TopicID.EQ(id).OR(p.PrerequisiteTopicID.EQ(id))))
	var blocked bool
	if err := db.QueryRow(ctx, tx, pg.SELECT(children.OR(linked))).Scan(&blocked); err != nil {
		return err
	}
	if blocked {
		return apperror.New(apperror.InvalidParentTopic, "сначала уберите дочерние темы и связи с пререквизитами", http.StatusUnprocessableEntity)
	}

	return nil
}
