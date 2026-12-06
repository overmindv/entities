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
	condition = catalogAfter(condition, t.Name, t.ID, options)
	if options.CursorPage {
		return cursorCatalogPage(r.catalogRead(t, publicUniversities), universityColumns(t), condition, t.Name, t.ID, nil, options)
	}

	return r.catalogRead(t, publicUniversities).SELECT(universityColumns(t)).WHERE(condition).
		ORDER_BY(t.Name.ASC(), t.ID.ASC()).LIMIT(int64(options.Limit)).OFFSET(int64(options.Offset))
}

func (r *Postgres) programPage(parentID string, options domain.ListOptions) pg.Statement {
	t := programs
	condition := catalogFilter(t.DeletedAt, t.Status, t.Name, options)
	condition = catalogAfter(condition, t.Name, t.ID, options)
	if strings.TrimSpace(parentID) != "" {
		condition = condition.AND(t.UniversityID.EQ(db.UUID(parentID)))
	}
	read := r.catalogRead(t, publicPrograms)
	if r.publicReads && options.CursorPage {
		// Scalar lookup проверяет ту же view, не строя hash всех университетов до LIMIT.
		visible := publicPrograms.AS("cursor_visible_program")
		lookup := visible.SELECT(visible.ID).WHERE(visible.ID.EQ(t.ID))
		visibleID := pg.StringExp(pg.CustomExpression(pg.Token("("), lookup, pg.Token(")")))
		condition = condition.AND(t.Status.EQ(enum.CatalogStatus.Active)).AND(visibleID.EQ(t.ID))
		read = t
	}
	if options.CursorPage {
		return cursorCatalogPage(read, programColumns(t), condition, t.Name, t.ID, nil, options)
	}
	statement := read.SELECT(programColumns(t)).WHERE(condition).ORDER_BY(t.Name.ASC(), t.ID.ASC())

	return catalogPage(statement, options)
}

func (r *Postgres) coursePage(parentID string, options domain.ListOptions) pg.Statement {
	t := courses
	condition := catalogFilter(t.DeletedAt, t.Status, t.Name, options)
	condition = catalogAfter(condition, t.Name, t.ID, options)
	if strings.TrimSpace(parentID) != "" {
		condition = condition.AND(t.ProgramID.EQ(db.UUID(parentID)))
	}
	if options.CursorPage {
		return cursorCatalogPage(r.catalogRead(t, publicCourses), courseColumns(t), condition, t.Name, t.ID, nil, options)
	}
	statement := r.catalogRead(t, publicCourses).SELECT(courseColumns(t)).WHERE(condition).ORDER_BY(t.Name.ASC(), t.ID.ASC())

	return catalogPage(statement, options)
}

func catalogAfter(condition pg.BoolExpression, name, id pg.ColumnString, options domain.ListOptions) pg.BoolExpression {
	if !options.CursorPage || options.After == nil {
		return condition
	}
	position := options.After

	return condition.AND(pg.ROW(name, id).GT(pg.ROW(pg.Text(position.Name), db.UUID(position.ID))))
}

func topicAfter(condition pg.BoolExpression, options domain.ListOptions) pg.BoolExpression {
	if !options.CursorPage || options.After == nil {
		return condition
	}
	position := options.After
	t := topics

	return condition.AND(pg.ROW(t.OrderIndex, t.Title, t.ID).
		GT(pg.ROW(pg.Int(int64(position.OrderIndex)), pg.Text(position.Name), db.UUID(position.ID))))
}

func cursorCatalogPage(read pg.Table, columns pg.ColumnList, condition pg.BoolExpression,
	name, id pg.ColumnString, orderIndex pg.ColumnInteger, options domain.ListOptions,
) pg.Statement {
	return splitCatalogPage(read, columns, condition, name, id, orderIndex, int64(options.Limit)+1, 0)
}

func splitCatalogPage(read pg.Table, columns pg.ColumnList, condition pg.BoolExpression,
	name, id pg.ColumnString, orderIndex pg.ColumnInteger, limit, offset int64,
) pg.Statement {
	window := min(offset, math.MaxInt64-limit) + limit
	order := []pg.OrderByClause{name.ASC(), id.ASC()}
	if orderIndex != nil {
		order = append([]pg.OrderByClause{orderIndex.ASC()}, order...)
	}
	length := pg.IntExp(pg.Func("octet_length", name))
	// Литерал совпадает с предикатом индекса. Длинный TEXT не попадает в B-tree ключ.
	short := read.SELECT(columns).WHERE(condition.AND(length.LT_EQ(pg.RawInt("1024")))).
		ORDER_BY(order...).FETCH_FIRST(pg.Int(window)).ROWS_ONLY()
	long := read.SELECT(columns).WHERE(condition.AND(length.GT(pg.RawInt("1024")))).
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
