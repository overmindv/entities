package repository

import (
	"math"
	"strings"

	pg "github.com/go-jet/jet/v2/postgres"
	db "github.com/overmindv/entities/internal/adapter/postgres"
	"github.com/overmindv/entities/internal/adapter/postgres/generated/enum"
	"github.com/overmindv/entities/internal/domain"
)

func (r *Postgres) universityPage(options domain.ListOptions) pg.Statement {
	t := universities
	condition := t.DeletedAt.IS_NULL()
	if options.Status != "" {
		condition = condition.AND(pg.CAST(t.Status).AS_TEXT().EQ(pg.Text(options.Status)))
	}
	if options.Search != "" {
		pattern := pg.LOWER(pg.Text(catalogSearchPattern(options.Search)))
		condition = condition.AND(pg.LOWER(t.Name).LIKE(pattern).OR(pg.LOWER(t.ShortName).LIKE(pattern)))
	}
	condition, longCondition := catalogAfter(condition, t.Name, t.ID, options, false)
	if options.CursorPage {
		return cursorCatalogPage(r.catalogRead(t, publicUniversities), universityColumns(t), condition, longCondition, t.Name, t.ID, nil, options)
	}

	return r.catalogRead(t, publicUniversities).SELECT(universityColumns(t)).WHERE(condition).
		ORDER_BY(t.Name.ASC(), t.ID.ASC()).LIMIT(int64(options.Limit)).OFFSET(int64(options.Offset))
}

func (r *Postgres) programPage(parentID string, options domain.ListOptions) pg.Statement {
	t := programs
	scoped := strings.TrimSpace(parentID) != ""
	condition := catalogFilter(t.DeletedAt, t.Status, t.Name, options)
	condition, longCondition := catalogAfter(condition, t.Name, t.ID, options, scoped)
	if scoped {
		parent := t.UniversityID.EQ(db.UUID(parentID))
		condition = condition.AND(parent)
		if longCondition != nil {
			longCondition = longCondition.AND(parent)
		}
	}
	read := r.catalogRead(t, publicPrograms)
	if r.publicReads && options.CursorPage {
		// Scalar lookup проверяет ту же view, не строя hash всех университетов до LIMIT.
		visible := publicPrograms.AS("cursor_visible_program")
		lookup := visible.SELECT(visible.ID).WHERE(visible.ID.EQ(t.ID))
		visibleID := pg.StringExp(pg.CustomExpression(pg.Token("("), lookup, pg.Token(")")))
		active, visibleMatch := t.Status.EQ(enum.CatalogStatus.Active), visibleID.EQ(t.ID)
		condition = condition.AND(active).AND(visibleMatch)
		if longCondition != nil {
			longCondition = longCondition.AND(active).AND(visibleMatch)
		}
		read = t
	}
	if options.CursorPage {
		return cursorCatalogPage(read, programColumns(t), condition, longCondition, t.Name, t.ID, nil, options)
	}
	statement := read.SELECT(programColumns(t)).WHERE(condition).ORDER_BY(t.Name.ASC(), t.ID.ASC())

	return catalogPage(statement, options)
}

func (r *Postgres) coursePage(parentID string, options domain.ListOptions) pg.Statement {
	t := courses
	scoped := strings.TrimSpace(parentID) != ""
	condition := catalogFilter(t.DeletedAt, t.Status, t.Name, options)
	condition, longCondition := catalogAfter(condition, t.Name, t.ID, options, scoped)
	if scoped {
		parent := t.ProgramID.EQ(db.UUID(parentID))
		condition = condition.AND(parent)
		if longCondition != nil {
			longCondition = longCondition.AND(parent)
		}
	}
	if options.CursorPage {
		return cursorCatalogPage(r.catalogRead(t, publicCourses), courseColumns(t), condition, longCondition, t.Name, t.ID, nil, options)
	}
	statement := r.catalogRead(t, publicCourses).SELECT(courseColumns(t)).WHERE(condition).ORDER_BY(t.Name.ASC(), t.ID.ASC())

	return catalogPage(statement, options)
}

// nil во второй границе означает общий предикат короткой и длинной веток.
func catalogAfter(condition pg.BoolExpression, name, id pg.ColumnString, options domain.ListOptions, scoped bool) (pg.BoolExpression, pg.BoolExpression) {
	if !options.CursorPage || options.After == nil {
		return condition, nil
	}
	position := options.After
	key, value := pg.ROW(name, id), pg.ROW(pg.Text(position.Name), db.UUID(position.ID))
	strict := condition.AND(key.GT(value))
	if scoped && len(position.Name) <= 1024 {
		// Новая оценка нужна только короткой ветке с полным parent-индексом.
		// Исключаем равный ROW целиком, не UUID переименованной записи.
		return condition.AND(key.GT_EQ(value)).AND(key.NOT_EQ(value)), strict
	}

	return strict, nil
}

func topicAfter(condition pg.BoolExpression, options domain.ListOptions, scoped bool) (pg.BoolExpression, pg.BoolExpression) {
	if !options.CursorPage || options.After == nil {
		return condition, nil
	}
	position := options.After
	t := topics
	key := pg.ROW(t.OrderIndex, t.Title, t.ID)
	value := pg.ROW(pg.Int(int64(position.OrderIndex)), pg.Text(position.Name), db.UUID(position.ID))
	strict := condition.AND(key.GT(value))
	if scoped && len(position.Name) <= 1024 {
		return condition.AND(key.GT_EQ(value)).AND(key.NOT_EQ(value)), strict
	}

	return strict, nil
}

func cursorCatalogPage(read pg.Table, columns pg.ColumnList, condition, longCondition pg.BoolExpression,
	name, id pg.ColumnString, orderIndex pg.ColumnInteger, options domain.ListOptions,
) pg.Statement {
	if longCondition == nil {
		longCondition = condition
	}

	return splitCatalogBranches(read, columns, condition, longCondition, name, id, orderIndex, int64(options.Limit)+1, 0)
}

func splitCatalogPage(read pg.Table, columns pg.ColumnList, condition pg.BoolExpression,
	name, id pg.ColumnString, orderIndex pg.ColumnInteger, limit, offset int64,
) pg.Statement {
	return splitCatalogBranches(read, columns, condition, condition, name, id, orderIndex, limit, offset)
}

func splitCatalogBranches(read pg.Table, columns pg.ColumnList, shortCondition, longCondition pg.BoolExpression,
	name, id pg.ColumnString, orderIndex pg.ColumnInteger, limit, offset int64,
) pg.Statement {
	window := min(offset, math.MaxInt64-limit) + limit
	order := []pg.OrderByClause{name.ASC(), id.ASC()}
	if orderIndex != nil {
		order = append([]pg.OrderByClause{orderIndex.ASC()}, order...)
	}
	length := pg.IntExp(pg.Func("octet_length", name))
	// Литерал совпадает с предикатом индекса. Длинный TEXT не попадает в B-tree ключ.
	short := read.SELECT(columns).WHERE(shortCondition.AND(length.LT_EQ(pg.RawInt("1024")))).
		ORDER_BY(order...).FETCH_FIRST(pg.Int(window)).ROWS_ONLY()
	long := read.SELECT(columns).WHERE(longCondition.AND(length.GT(pg.RawInt("1024")))).
		ORDER_BY(order...).FETCH_FIRST(pg.Int(window)).ROWS_ONLY()
	merged := short.UNION_ALL(long).AsTable("cursor_page")
	mergedOrder := []pg.OrderByClause{name.From(merged).ASC(), id.From(merged).ASC()}
	if orderIndex != nil {
		mergedOrder = append([]pg.OrderByClause{orderIndex.From(merged).ASC()}, mergedOrder...)
	}
	// В первые k строк объединения входят только первые k строки каждой ветки.
	page := merged.SELECT(columns.From(merged)).ORDER_BY(mergedOrder...).FETCH_FIRST(pg.Int(limit)).ROWS_ONLY()
	if offset != 0 {
		page = page.OFFSET(offset)
	}

	return page
}
