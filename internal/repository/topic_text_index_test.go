package repository

import (
	"context"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/overmindv/entities/internal/domain"
	"github.com/pressly/goose/v3"
)

const (
	topicWrongNewIndex    = "wrong-new"
	topicWrongOldIndex    = "wrong-old"
	topicInterruptedIndex = "interrupted"
	topicSearchPathReplay = "search-path-replay"
	topicPublicSchema     = "public"
)

//nolint:paralleltest // Проверяет повтор миграции в собственной схеме.
func TestTopicTextMigration(t *testing.T) {
	for _, failure := range []string{"valid", topicWrongNewIndex, topicWrongOldIndex, topicInterruptedIndex, "search-path", topicSearchPathReplay} {
		t.Run(failure, func(t *testing.T) {
			f := newTopicTextFixture(t)
			seedTopicText(t, f, 0, false)
			topicTextExec(t, f, `INSERT INTO topics(title,slug,status,created_by,updated_by)
				VALUES ($1,'long-draft','draft',$3,$3),($2,'long-active','active',$3,$3)`,
				topicWideTitle(t), strings.Repeat("compressible ", 400), cursorActor)
			original := topicCommittedState(t, f)
			switch failure {
			case topicWrongNewIndex:
				topicTextExec(t, f, "CREATE INDEX topics_public_short_page_idx ON topics (id)")
			case topicWrongOldIndex:
				topicTextExec(t, f, "DROP INDEX topics_public_page_idx; CREATE INDEX topics_public_page_idx ON topics (id)")
			case topicInterruptedIndex:
				createInvalidCatalogIndex(t, f, "topics", "topics_public_short_page_idx",
					"CREATE INDEX CONCURRENTLY topics_public_short_page_idx ON topics (order_index,title,id) WHERE status='active' AND deleted_at IS NULL AND octet_length(title)<=1024")
			case "search-path", topicSearchPathReplay:
				neighborSchema, neighborIndex, newIndex := topicPublicSchema, false, false
				if failure == topicSearchPathReplay {
					neighbor := newTopicTextFixture(t)
					neighborSchema, neighborIndex, newIndex = neighbor.schema, true, true
					if err := f.migrate(t.Context(), "../../migrations"); err != nil {
						t.Fatal(err)
					}
					topicTextExec(t, f, "DELETE FROM goose_db_version WHERE version_id=202612060001")
				}
				config := f.pool.Config().ConnConfig.Copy()
				config.RuntimeParams["search_path"] = f.schema + "," + neighborSchema
				db := stdlib.OpenDB(*config)
				defer func() { _ = db.Close() }()
				provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS("../../migrations"),
					goose.WithAllowOutofOrder(true), goose.WithExcludeVersions([]int64{202609040001}))
				if err != nil {
					t.Fatal(err)
				}
				if _, err = provider.Up(t.Context()); err == nil || !strings.Contains(err.Error(), "single-schema") {
					t.Fatal("ambiguous search_path accepted", err)
				}
				var created, preserved bool
				if err = f.pool.QueryRow(t.Context(), `SELECT to_regclass('topics_public_short_page_idx') IS NOT NULL,
					to_regclass(format('%I.topics_public_page_idx',$1::text)) IS NOT NULL`, neighborSchema).
					Scan(&created, &preserved); err != nil || created != newIndex || preserved != neighborIndex {
					t.Fatal("rejected search_path changed indexes", err)
				}
			}
			if failure == topicWrongNewIndex || failure == topicWrongOldIndex || failure == topicInterruptedIndex {
				if err := f.migrate(t.Context(), "../../migrations"); err == nil || !strings.Contains(err.Error(), "unexpected definition") {
					t.Fatal("unsafe index accepted", err)
				}
				var preserved, applied bool
				if err := f.pool.QueryRow(t.Context(), `SELECT to_regclass('topics_public_page_idx') IS NOT NULL,
					EXISTS(SELECT 1 FROM goose_db_version WHERE version_id=$1 AND is_applied)`, topicTextVersion).
					Scan(&preserved, &applied); err != nil || !preserved || applied {
					t.Fatal("failed migration removed old index or advanced version", err)
				}
				index := "topics_public_short_page_idx"
				if failure == topicWrongOldIndex {
					index = "topics_public_page_idx"
				}
				// Имя выбирается только из двух констант этой фикстуры.
				topicTextExec(t, f, "DROP INDEX CONCURRENTLY "+index)
			}
			if err := f.migrate(t.Context(), "../../migrations"); err != nil {
				t.Fatal("migration retry failed", err)
			}
			if topicCommittedState(t, f) != original {
				t.Fatal("migration changed existing long titles or business state")
			}
			topicTextExec(t, f, "DELETE FROM goose_db_version WHERE version_id=202612060001")
			if err := f.migrate(t.Context(), "../../migrations"); err != nil {
				t.Fatal("valid indexes rejected on replay", err)
			}
			var valid int
			if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM pg_index
				WHERE indexrelid IN ('topics_public_short_page_idx'::regclass,'topics_public_long_page_idx'::regclass)
				AND indisvalid AND indisready AND indislive`).Scan(&valid); err != nil || valid != 2 {
				t.Fatal("new indexes are not ready", err)
			}
			topicTextExec(t, f, `INSERT INTO topics(title,slug,status,created_by,updated_by)
				VALUES ($1,'published-wide','active',$2,$2)`, topicWideTitle(t), cursorActor)
			before := topicCommittedState(t, f)
			db := stdlib.OpenDB(*f.pool.Config().ConnConfig)
			defer func() { _ = db.Close() }()
			provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS("../../migrations"),
				goose.WithExcludeVersions([]int64{202609040001}))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = provider.Down(t.Context()); err == nil || !strings.Contains(err.Error(), "forward-only") {
				t.Fatal("unsafe rollback accepted", err)
			}
			if version, versionErr := provider.GetDBVersion(t.Context()); versionErr != nil || version != topicTextVersion {
				t.Fatal("refused rollback changed migration version", versionErr)
			}
			if topicCommittedState(t, f) != before {
				t.Fatal("migration replay or refused rollback changed business data")
			}
		})
	}
}

func topicTextExec(tb testing.TB, f *cursorFixture, query string, args ...any) {
	tb.Helper()
	if _, err := f.pool.Exec(tb.Context(), query, args...); err != nil {
		tb.Fatal(err)
	}
}

//nolint:paralleltest // Сравнивает все страницы на собственных записях.
func TestTopicTextPages(t *testing.T) {
	f := newTopicTextFixture(t)
	seedTopicText(t, f, 0, false)
	if err := f.migrate(t.Context(), "../../migrations"); err != nil {
		t.Fatal(err)
	}
	store := New(f.pool)
	var parentID string
	for i, title := range []string{"Same title", "Same title", topicWideTitle(t), "100% SQL", "under_score", "АЛГОРИТМ", topicWideTitle(t)} {
		_, err := store.CreateTopic(t.Context(), domain.Topic{
			Title:      title,
			Slug:       uuid.NewString(),
			CourseID:   stringPointer(cursorCourse),
			OrderIndex: i % 2,
			Status:     domain.StatusActive,
			Difficulty: "basic",
			CreatedBy:  cursorActor,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := f.pool.QueryRow(t.Context(), "SELECT id::text FROM topics ORDER BY id LIMIT 1").Scan(&parentID); err != nil {
		t.Fatal(err)
	}
	child, childErr := store.CreateTopic(t.Context(), domain.Topic{
		Title:         topicWideTitle(t),
		Slug:          uuid.NewString(),
		CourseID:      stringPointer(cursorCourse),
		ParentTopicID: &parentID,
		Status:        domain.StatusActive,
		Difficulty:    "basic",
		CreatedBy:     cursorActor,
	})
	if childErr != nil {
		t.Fatal(childErr)
	}
	for _, reader := range []*Postgres{store, store.PublicReads()} {
		var expected []string
		rows, err := f.pool.Query(t.Context(), "SELECT id::text FROM topics ORDER BY order_index,title,id")
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			expected = append(expected, id)
		}
		if err = rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		for _, keyset := range []bool{false, true} {
			var actual []string
			options := domain.ListOptions{
				Limit:      2,
				CursorPage: keyset,
			}
			for range 10 {
				items, loadErr := reader.ListTopics(t.Context(), "", options)
				if loadErr != nil {
					t.Fatal(loadErr)
				}
				if len(items) == 0 {
					break
				}
				if keyset && len(items) > options.Limit {
					items = items[:options.Limit]
				}
				for _, item := range items {
					actual = append(actual, item.ID)
				}
				last := items[len(items)-1]
				options.After = &domain.CatalogPosition{
					ID:         last.ID,
					Name:       last.Title,
					OrderIndex: last.OrderIndex,
				}
				options.Offset += len(items)
			}
			if !reflect.DeepEqual(actual, expected) {
				t.Error("topic pages changed complete order", keyset, actual, expected)
			}
		}
		for search, count := range map[string]int{"%": 1, "under_": 1, "'; SELECT pg_sleep(10); --": 0} {
			items, searchErr := reader.ListTopics(t.Context(), "", domain.ListOptions{
				Limit:  20,
				Search: search,
			})
			if searchErr != nil || len(items) != count {
				t.Error("literal search changed", searchErr, search, len(items))
			}
		}
		items, err := reader.ListTopics(context.Background(), "", domain.ListOptions{
			Limit:  20,
			Offset: math.MaxInt,
		})
		if err != nil || len(items) != 0 {
			t.Error("large offset overflowed", err)
		}
	}
	topicTextExec(t, f, "UPDATE topics SET status='hidden' WHERE id=$1", parentID)
	for _, parent := range []string{"", cursorCourse} {
		for _, keyset := range []bool{false, true} {
			items, loadErr := store.PublicReads().ListTopics(t.Context(), parent, domain.ListOptions{
				Limit:      20,
				CursorPage: keyset,
			})
			if loadErr != nil || len(items) != 6 {
				t.Fatal("hidden parent did not hide exactly its long child", loadErr, len(items))
			}
			for _, item := range items {
				if item.ID == parentID || item.ID == child.ID {
					t.Error("long title bypassed public ancestor visibility")
				}
			}
		}
	}
	topicTextExec(t, f, "UPDATE courses SET deleted_at=now() WHERE id=$1", cursorCourse)
	for _, keyset := range []bool{false, true} {
		items, loadErr := store.PublicReads().ListTopics(t.Context(), "", domain.ListOptions{
			Limit:      20,
			CursorPage: keyset,
		})
		if loadErr != nil || len(items) != 0 {
			t.Error("deleted course exposed long topics", loadErr)
		}
	}
}
