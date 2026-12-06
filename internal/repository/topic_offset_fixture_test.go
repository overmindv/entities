package repository

import (
	"testing"

	pg "github.com/go-jet/jet/v2/postgres"
	"github.com/jackc/pgx/v5/pgxpool"

	db "github.com/overmindv/entities/internal/adapter/postgres"
	"github.com/overmindv/entities/internal/adapter/postgres/generated/enum"
	"github.com/overmindv/entities/internal/domain"
)

type topicOffsetDataset struct {
	name  string
	long  int
	dense bool
	tree  bool
	wide  bool
}

func newTopicOffsetFixture(tb testing.TB, count int, dataset topicOffsetDataset) *cursorFixture {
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
	seedTopicText(tb, f, count, false)
	if dataset.long != 0 {
		title := ""
		if dataset.wide {
			title = topicWideTitle(tb)
		}
		topicTextExec(tb, f, `UPDATE topics t SET title=t.title||CASE WHEN $3='' THEN repeat(' long',800) ELSE $3 END
			FROM generate_series(1,$1)n WHERE n%$2=0
			AND t.id=('44000000-0000-4000-8000-'||lpad(n::text,12,'0'))::uuid`, count, dataset.long, title)
	}
	if dataset.dense {
		topicTextExec(tb, f, "UPDATE topics SET order_index=0")
	}
	if dataset.tree {
		topicTextExec(tb, f, `UPDATE topics t SET parent_topic_id=
			('44000000-0000-4000-8000-'||lpad((n/10)::text,12,'0'))::uuid
			FROM generate_series(10,$1)n
			WHERE t.id=('44000000-0000-4000-8000-'||lpad(n::text,12,'0'))::uuid`, count)
	}
	topicTextExec(tb, f, "VACUUM (ANALYZE, INDEX_CLEANUP ON) topics")

	return f
}

// Запрос до OVM-385 оставлен для сравнения на той же схеме и данных.
func topicOffsetCourseReference(parentID string, options domain.ListOptions) pg.Statement {
	t := topics
	walk := pg.CTE("visible")
	course := db.UUID(parentID)
	inCourse := t.CourseID.EQ(course).AND(t.Status.EQ(enum.CatalogStatus.Active)).AND(t.DeletedAt.IS_NULL())
	publicCourse := publicCourses.SELECT(pg.Int32(1)).WHERE(courses.ID.EQ(course))
	roots := t.SELECT(topicColumns(t)).WHERE(inCourse.AND(t.ParentTopicID.IS_NULL()).AND(pg.EXISTS(publicCourse)))
	child := pg.LATERAL(t.SELECT(topicColumns(t)).WHERE(inCourse.AND(t.ParentTopicID.EQ(t.ID.From(walk)))).OFFSET(0)).AS("child")
	walk.AS(roots.UNION_ALL(walk.CROSS_JOIN(child).SELECT(topicColumns(t).From(child))))
	condition := pg.Bool(true)
	if options.Status != "" && options.Status != string(domain.StatusActive) {
		condition = pg.Bool(false)
	}
	if options.Search != "" {
		condition = condition.AND(catalogSearch(t.Title.From(walk), options.Search))
	}
	page := walk.SELECT(topicColumns(t).From(walk)).WHERE(condition).
		ORDER_BY(t.OrderIndex.From(walk).ASC(), t.Title.From(walk).ASC(), t.ID.From(walk).ASC())

	return pg.WITH_RECURSIVE(walk)(catalogPage(page, options))
}
