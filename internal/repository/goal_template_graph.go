package repository

import (
	"context"
	"net/http"

	pg "github.com/go-jet/jet/v2/postgres"
	"github.com/jackc/pgx/v5"
	db "github.com/overmindv/entities/internal/adapter/postgres"
	"github.com/overmindv/entities/internal/apperror"
)

const (
	maxGoalTemplateGraphTopics = 4096
	maxGoalTemplateGraphEdges  = 32768
)

func validateGoalTemplateGraph(ctx context.Context, tx pgx.Tx, programID string, targets []string) error {
	topics, err := goalTemplateGraphTopics(ctx, tx, programID, targets)
	if err != nil {
		return err
	}
	ids := pg.SELECT(unnestTopicIDs(topics).AS("id")).AsTable("targets")
	id := pg.StringColumn("id").From(ids)
	edge := prerequisites
	dependencies := goalTemplateDependencies(id)
	statement := ids.CROSS_JOIN(dependencies).
		SELECT(pg.CAST(id).AS_TEXT(), pg.CAST(edge.PrerequisiteTopicID.From(dependencies)).AS_TEXT()).
		LIMIT(maxGoalTemplateGraphEdges + 1)
	rows, err := db.Query(ctx, tx, statement)
	if err != nil {
		return err
	}
	defer rows.Close()

	// Убираем темы без пререквизитов. Если остались вершины, в графе есть цикл.
	remaining := make(map[string]int, len(topics))
	dependents := make(map[string][]string, len(topics))
	for _, id := range topics {
		remaining[id] = 0
	}
	edges := 0
	for rows.Next() {
		var topicID, prerequisiteID string
		if scanErr := rows.Scan(&topicID, &prerequisiteID); scanErr != nil {
			return scanErr
		}
		edges++
		if edges > maxGoalTemplateGraphEdges {
			return invalidGoalTemplateGraph()
		}
		remaining[topicID]++
		dependents[prerequisiteID] = append(dependents[prerequisiteID], topicID)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return rowsErr
	}
	resolved := make([]string, 0, len(topics))
	for _, id := range topics {
		if remaining[id] == 0 {
			resolved = append(resolved, id)
		}
	}
	for i := 0; i < len(resolved); i++ {
		for _, id := range dependents[resolved[i]] {
			remaining[id]--
			if remaining[id] == 0 {
				resolved = append(resolved, id)
			}
		}
	}
	if len(resolved) != len(topics) {
		return invalidGoalTemplateGraph()
	}

	return nil
}

func goalTemplateGraphTopics(ctx context.Context, tx pgx.Tx, programID string, targets []string) ([]string, error) {
	id := pg.StringColumn("id")
	reachable := pg.CTE("reachable", id)
	dependencies := goalTemplateDependencies(id)
	reachable.AS(pg.SELECT(unnestTopicIDs(targets)).
		UNION(reachable.CROSS_JOIN(dependencies).SELECT(prerequisites.PrerequisiteTopicID.From(dependencies))))

	// LIMIT ограничивает обход до проверки доступности каждой темы.
	bounded := reachable.SELECT(id).LIMIT(maxGoalTemplateGraphTopics + 1).AsTable("bounded")
	boundedID := id.From(bounded)
	available := pg.LATERAL(publicTopics.INNER_JOIN(courses, courses.ID.EQ(topics.CourseID)).
		SELECT(pg.Bool(true).AS("active")).
		WHERE(topics.ID.EQ(boundedID).AND(courses.ProgramID.EQ(db.UUID(programID)))).LIMIT(1)).AS("available")
	active := pg.BoolColumn("active").From(available)
	statement := pg.WITH_RECURSIVE(reachable)(bounded.LEFT_JOIN(available, pg.Bool(true)).
		SELECT(pg.CAST(boundedID).AS_TEXT(), pg.COALESCE(active, pg.Bool(false))))
	rows, err := db.Query(ctx, tx, statement)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	topics := make([]string, 0, len(targets))
	for rows.Next() {
		var id string
		var active bool
		if scanErr := rows.Scan(&id, &active); scanErr != nil {
			return nil, scanErr
		}
		if !active || len(topics) >= maxGoalTemplateGraphTopics {
			return nil, invalidGoalTemplateGraph()
		}
		topics = append(topics, id)
	}

	return topics, rows.Err()
}

func unnestTopicIDs(ids []string) pg.Expression {
	return pg.Func("unnest", pg.CAST(pg.CAST(db.Param(ids)).AS_TEXT_ARRAY()).AS("uuid[]"))
}

func goalTemplateDependencies(id pg.StringExpression) pg.SelectTable {
	edge := prerequisites
	// OFFSET сохраняет поиск по индексу для каждой посещённой темы.
	return pg.LATERAL(edge.SELECT(edge.PrerequisiteTopicID).WHERE(edge.TopicID.EQ(id)).OFFSET(0)).AS("dependencies")
}

func invalidGoalTemplateGraph() error {
	return apperror.New(apperror.GoalTemplateInvalidGraph, "темы недоступны в программе или граф пререквизитов некорректен", http.StatusUnprocessableEntity)
}
