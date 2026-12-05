package repository

import (
	"context"
	"net/http"
	"strings"

	pg "github.com/go-jet/jet/v2/postgres"

	db "github.com/overmindv/entities/internal/adapter/postgres"
	"github.com/overmindv/entities/internal/adapter/postgres/generated/enum"
	"github.com/overmindv/entities/internal/apperror"
	"github.com/overmindv/entities/internal/domain"
)

// ListTopicTree читает полный набор одним snapshot, не накапливая неограниченный ответ.
func (r *Postgres) ListTopicTree(ctx context.Context, courseID string) ([]domain.Topic, error) {
	queryCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	rows, err := db.Query(queryCtx, r.pool, r.topicTreePage(courseID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.Topic, 0)
	textBytes := 0
	for rows.Next() {
		if len(result) == domain.MaxTopicTreeNodes {
			cancel()

			return nil, topicTreeReadLimit()
		}
		item, scanErr := scanTopic(rows)
		if scanErr != nil {
			cancel()

			return nil, scanErr
		}
		textBytes += len(item.Title) + len(item.Slug) + len(item.Description) + len(item.Difficulty)
		if item.LearningMetadata != nil {
			for _, outcome := range item.LearningMetadata.Outcomes {
				textBytes += len(outcome)
			}
		}
		if textBytes > domain.MaxTopicTreeBytes {
			// Close без отмены запроса мог бы дочитать оставшиеся строки в pgx.
			cancel()

			return nil, topicTreeReadLimit()
		}
		result = append(result, item)
	}

	return result, rows.Err()
}

func (r *Postgres) topicTreePage(courseID string) pg.Statement {
	t := topics
	condition := t.DeletedAt.IS_NULL()
	if strings.TrimSpace(courseID) != "" {
		condition = condition.AND(t.CourseID.EQ(db.UUID(courseID)))
	}
	if r.publicReads {
		return publicTopicTreePage(condition)
	}
	// При переполнении порядок не важен: ни одна из этих строк не попадет в ответ.
	page := t.SELECT(t.ID).WHERE(condition).LIMIT(domain.MaxTopicTreeNodes + 1).AsTable("tree_page")

	return t.INNER_JOIN(page, t.ID.EQ(t.ID.From(page))).SELECT(topicColumns(t)).
		ORDER_BY(t.OrderIndex.ASC(), t.Title.ASC(), t.ID.ASC())
}

func publicTopicTreePage(condition pg.BoolExpression) pg.Statement {
	t := topics
	depth := pg.IntegerColumn("tree_depth")
	walk := pg.CTE("tree_visible")
	active := condition.AND(t.Status.EQ(enum.CatalogStatus.Active))
	course := publicCourses.SELECT(pg.Int32(1)).WHERE(courses.ID.EQ(t.CourseID))
	roots := t.SELECT(t.ID, t.CourseID, pg.Int32(1).AS("tree_depth")).WHERE(active.AND(t.ParentTopicID.IS_NULL()).
		AND(t.CourseID.IS_NULL().OR(pg.EXISTS(course))))
	sameCourse := pg.BoolExp(pg.BinaryOperator(t.CourseID, t.CourseID.From(walk), "IS NOT DISTINCT FROM"))
	// Дополнительный уровень нужен для явного отказа, а не обрезки глубокого дерева.
	child := pg.LATERAL(t.SELECT(t.ID, t.CourseID).WHERE(active.AND(sameCourse).
		AND(t.ParentTopicID.EQ(t.ID.From(walk))).AND(depth.From(walk).LT(pg.Int32(domain.MaxTopicTreeDepth + 1)))).OFFSET(0)).AS("child")
	walk.AS(roots.UNION_ALL(walk.CROSS_JOIN(child).SELECT(t.ID.From(child), t.CourseID.From(child), depth.From(walk).ADD(pg.Int32(1)))))
	// LIMIT до сортировки позволяет остановить рекурсивный обход по бюджету узлов.
	page := walk.SELECT(t.ID.From(walk)).LIMIT(domain.MaxTopicTreeNodes + 1).OFFSET(0).AsTable("tree_page")

	return pg.WITH_RECURSIVE(walk)(t.INNER_JOIN(page, t.ID.EQ(t.ID.From(page))).SELECT(topicColumns(t)).
		ORDER_BY(t.OrderIndex.ASC(), t.Title.ASC(), t.ID.ASC()))
}

func topicTreeReadLimit() error {
	return apperror.New(apperror.TopicTreeLimitExceeded, "дерево тем превышает лимит; используйте список с пагинацией", http.StatusUnprocessableEntity)
}
