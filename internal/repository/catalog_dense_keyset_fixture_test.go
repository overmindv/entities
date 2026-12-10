package repository

import (
	"testing"

	pg "github.com/go-jet/jet/v2/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	db "github.com/overmindv/entities/internal/adapter/postgres"
	"github.com/overmindv/entities/internal/adapter/postgres/generated/enum"
	"github.com/overmindv/entities/internal/domain"
)

func newDenseKeysetFixture(tb testing.TB, tc sparseCursorCase, count, rare int) *cursorFixture {
	tb.Helper()
	f := newCursorFixture(tb, false)
	if err := f.migrate(tb.Context(), "../../migrations"); err != nil {
		tb.Fatal(err)
	}
	config := f.pool.Config().Copy()
	config.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(tb.Context(), config)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(pool.Close)
	f.pool = pool
	topicTextExec(tb, f, `INSERT INTO universities(id,name,status,created_by,updated_by)
		VALUES ($1,'Primary university','active',$3,$3),($2,'Rare university','active',$3,$3)`, cursorUniversity, cursorSparseUniversity, cursorActor)
	if tc.table != string(domain.CatalogPrograms) {
		topicTextExec(tb, f, `INSERT INTO programs(id,university_id,name,status,created_by,updated_by)
			VALUES ($1,$2,'Primary program','active',$5,$5),($3,$4,'Rare program','active',$5,$5)`,
			cursorProgram, cursorUniversity, cursorSparseProgram, cursorSparseUniversity, cursorActor)
	}
	if tc.table == string(domain.CatalogTopics) {
		topicTextExec(tb, f, `INSERT INTO courses(id,program_id,name,slug,status,created_by,updated_by)
			VALUES ($1,$2,'Primary course','primary','active',$5,$5),($3,$4,'Rare course','rare','active',$5,$5)`,
			cursorCourse, cursorProgram, cursorSparseCourse, cursorSparseProgram, cursorActor)
	}
	if count == 0 {
		return f
	}
	if rare < 1 || count%rare != 0 {
		tb.Fatal("fixture requires an evenly distributed rare parent")
	}
	table, parent := pgx.Identifier{tc.table}.Sanitize(), pgx.Identifier{tc.parentColumn}.Sanitize()
	name, extraColumns, extraValues, status := "name", "", "", string(domain.StatusDraft)
	if tc.table != string(domain.CatalogPrograms) {
		extraColumns, extraValues, status = ",slug", ",'row-'||n", string(domain.StatusActive)
	}
	if tc.table == string(domain.CatalogTopics) {
		name, extraColumns, extraValues = "title", ",slug,order_index", ",'row-'||n,0"
	}
	query := "INSERT INTO " + table + "(id," + parent + "," + pgx.Identifier{name}.Sanitize() + ",status,created_by,updated_by" + extraColumns + ") " +
		"SELECT ($2||lpad(n::text,12,'0'))::uuid,CASE WHEN n%$3=0 THEN $4::uuid ELSE $5::uuid END," +
		"'Same name',$6::catalog_status,$7::uuid,$7::uuid" + extraValues + " FROM generate_series(1,$1)n"
	topicTextExec(tb, f, query, count, tc.prefix, count/rare, tc.parent, tc.initial, status, cursorActor)
	topicTextExec(tb, f, "VACUUM (ANALYZE) "+table)

	return f
}

type denseKeysetSelect struct {
	read    pg.Table
	columns pg.ColumnList
	name    pg.ColumnString
	id      pg.ColumnString
	order   pg.ColumnInteger
}

func denseKeysetSelection(store *Postgres, tc sparseCursorCase) denseKeysetSelect {
	var page denseKeysetSelect
	switch tc.table {
	case string(domain.CatalogPrograms):
		t := programs
		page = denseKeysetSelect{
			read:    store.catalogRead(t, publicPrograms),
			columns: programColumns(t),
			name:    t.Name,
			id:      t.ID,
		}
	case string(domain.CatalogCourses):
		t := courses
		page = denseKeysetSelect{
			read:    store.catalogRead(t, publicCourses),
			columns: courseColumns(t),
			name:    t.Name,
			id:      t.ID,
		}
	case string(domain.CatalogTopics):
		t := topics
		page = denseKeysetSelect{
			read:    store.catalogRead(t, publicTopics),
			columns: topicColumns(t),
			name:    t.Title,
			id:      t.ID,
			order:   t.OrderIndex,
		}
	}

	return page
}

func denseKeysetPage(store *Postgres, tc sparseCursorCase, options domain.ListOptions) pg.Statement {
	switch tc.table {
	case string(domain.CatalogPrograms):
		return store.programPage(tc.parent, options)
	case string(domain.CatalogCourses):
		return store.coursePage(tc.parent, options)
	default:
		return store.topicPage(tc.parent, options)
	}
}

// SQL курсорных страниц до OVM-386, независимо от будущей формы runtime-предиката.
func denseKeysetReference(store *Postgres, tc sparseCursorCase, options domain.ListOptions) pg.Statement {
	page := denseKeysetSelection(store, tc)
	var condition pg.BoolExpression
	var parent pg.ColumnString
	switch tc.table {
	case string(domain.CatalogPrograms):
		condition = catalogFilter(programs.DeletedAt, programs.Status, programs.Name, options)
		parent = programs.UniversityID
	case string(domain.CatalogCourses):
		condition = catalogFilter(courses.DeletedAt, courses.Status, courses.Name, options)
		parent = courses.ProgramID
	default:
		condition = catalogFilter(topics.DeletedAt, topics.Status, topics.Title, options)
		parent = topics.CourseID
	}
	if options.After != nil {
		key := pg.ROW(page.name, page.id)
		value := pg.ROW(pg.Text(options.After.Name), db.UUID(options.After.ID))
		if page.order != nil {
			key = pg.ROW(page.order, page.name, page.id)
			value = pg.ROW(pg.Int(int64(options.After.OrderIndex)), pg.Text(options.After.Name), db.UUID(options.After.ID))
		}
		condition = condition.AND(key.GT(value))
	}
	if tc.parent != "" {
		condition = condition.AND(parent.EQ(db.UUID(tc.parent)))
	}
	if store.publicReads && tc.table == string(domain.CatalogPrograms) {
		visible := publicPrograms.AS("cursor_visible_program")
		lookup := visible.SELECT(visible.ID).WHERE(visible.ID.EQ(programs.ID))
		visibleID := pg.StringExp(pg.CustomExpression(pg.Token("("), lookup, pg.Token(")")))
		condition = condition.AND(programs.Status.EQ(enum.CatalogStatus.Active)).AND(visibleID.EQ(programs.ID))
		page.read = programs
	}

	return cursorCatalogPage(page.read, page.columns, condition, nil, page.name, page.id, page.order, options)
}

func denseKeysetLoad(tb testing.TB, f *cursorFixture, tc sparseCursorCase, statement pg.Statement) []string {
	tb.Helper()
	rows, err := db.Query(tb.Context(), f.pool, statement)
	if err != nil {
		tb.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		switch tc.table {
		case string(domain.CatalogPrograms):
			item, scanErr := scanProgram(rows)
			id, err = item.ID, scanErr
		case string(domain.CatalogCourses):
			item, scanErr := scanCourse(rows)
			id, err = item.ID, scanErr
		default:
			item, scanErr := scanTopic(rows)
			id, err = item.ID, scanErr
		}
		if err != nil {
			tb.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		tb.Fatal(err)
	}

	return ids
}
