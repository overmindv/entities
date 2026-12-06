package repository

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/overmindv/entities/internal/domain"
	"github.com/overmindv/entities/internal/httpapi"
	"github.com/overmindv/entities/internal/service"
	"github.com/pressly/goose/v3"
)

const (
	cursorCacheControl   = "no-store"
	lockNotAvailableCode = "55P03"
)

type cursorHTTPFixture struct {
	mux   *http.ServeMux
	token string
}

type cursorPageBody struct {
	Items []json.RawMessage `json:"items"`
	Next  string            `json:"next_cursor"`
}

type cursorItem struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Title string `json:"title"`
}

func TestCatalogCursorQueries(t *testing.T) {
	t.Parallel()
	store := New(testCatalogPool(t, ""))
	for _, reader := range []*Postgres{store, store.PublicReads()} {
		for _, tc := range cursorCases(reader) {
			if _, err := tc.load(t.Context(), domain.ListOptions{
				Limit:      1,
				CursorPage: true,
			}); err != nil {
				t.Error(tc.name, err)
			}
		}
	}
}

func TestCatalogCursorQueryParameters(t *testing.T) {
	t.Parallel()
	store := New(nil)
	name := "x'); SELECT pg_sleep(10); --"
	position := domain.CatalogPosition{
		Name:       name,
		ID:         uuid.NewString(),
		OrderIndex: 2,
	}
	for _, reader := range []*Postgres{store, store.PublicReads()} {
		for _, tc := range cursorCases(reader) {
			query, args := tc.statement(domain.ListOptions{
				Limit:      20,
				CursorPage: true,
				After:      &position,
			}).Sql()
			if strings.Contains(query, name) || strings.Contains(query, "OFFSET") {
				t.Error("cursor value became SQL", tc.name)
			}
			found := false
			for _, arg := range args {
				if text, ok := arg.(string); ok && text == name {
					found = true
				}
			}
			if !found {
				t.Error("cursor key was not bound as a parameter", tc.name)
			}
		}
	}
}

func TestCatalogCursorPostgres(t *testing.T) {
	t.Parallel()
	f := newCursorFixture(t, true)
	store := New(f.pool)
	longCourse := cursorLongRows(t, store)
	if err := f.migrate(t.Context(), "../../migrations"); err != nil {
		t.Fatal(err)
	}
	f.logCursorIndexSize(t)
	longCourse.Name += " changed"
	longCourse.UpdatedBy = cursorActor
	if _, err := store.UpdateCourse(t.Context(), longCourse); err != nil {
		t.Fatal("long existing label cannot be updated after migration", err)
	}
	h := cursorHTTPFixture{
		mux:   http.NewServeMux(),
		token: strings.Repeat("c", 32),
	}
	if err := httpapi.Register(h.mux, service.New(store), service.New(store.PublicReads()), h.token,
		slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	testCursorHTTPParity(t, h)
	testCursorLongPage(t, h, store)
	testCursorMutations(t, h, store)
	testCursorAncestorVisibility(t, h, store)
	testCursorDeepPage(t, f, store)
	testCursorDenseTies(t, f, store)
	testCursorSparseParent(t, f, store)
	testCursorMigrationRetry(t)
}

func cursorLongRows(t *testing.T, store *Postgres) domain.Course {
	t.Helper()
	data := make([]byte, 3072)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	label := "property long m" + base64.RawURLEncoding.EncodeToString(data)
	course, err := store.CreateCourse(t.Context(), domain.Course{
		Name:      label,
		Slug:      uuid.NewString(),
		ProgramID: stringPointer(cursorProgram),
		CreatedBy: cursorActor,
		Status:    domain.StatusActive,
	})
	if err != nil {
		t.Fatal("baseline rejects the long-label fixture", err)
	}
	var storedBytes int
	if err = store.pool.QueryRow(t.Context(), "SELECT pg_column_size(name) FROM courses WHERE id=$1", course.ID).Scan(&storedBytes); err != nil || storedBytes < 3000 {
		t.Fatal("long-label fixture must exceed a B-tree entry", err)
	}
	if _, err = store.CreateTopic(t.Context(), domain.Topic{
		CourseID:   stringPointer(cursorCourse),
		Title:      label,
		Slug:       uuid.NewString(),
		Difficulty: "basic",
		Status:     domain.StatusDraft,
		CreatedBy:  cursorActor,
	}); err != nil {
		t.Fatal("baseline rejects a long draft title", err)
	}
	if _, err = store.CreateTopic(t.Context(), domain.Topic{
		CourseID:   stringPointer(cursorCourse),
		Title:      "property long n" + strings.Repeat("n", 2048),
		Slug:       uuid.NewString(),
		Difficulty: "basic",
		Status:     domain.StatusActive,
		CreatedBy:  cursorActor,
	}); err != nil {
		t.Fatal("baseline rejects a compressible active title", err)
	}
	for _, title := range []string{"property long 0", "property long z"} {
		if _, err = store.CreateCourse(t.Context(), domain.Course{
			Name:      title,
			Slug:      uuid.NewString(),
			ProgramID: stringPointer(cursorProgram),
			CreatedBy: cursorActor,
			Status:    domain.StatusActive,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err = store.CreateTopic(t.Context(), domain.Topic{
			CourseID:   stringPointer(cursorCourse),
			Title:      title,
			Slug:       uuid.NewString(),
			Difficulty: "basic",
			Status:     domain.StatusActive,
			CreatedBy:  cursorActor,
		}); err != nil {
			t.Fatal(err)
		}
	}

	return course
}

func testCursorLongPage(t *testing.T, h cursorHTTPFixture, store *Postgres) {
	t.Helper()
	for _, public := range []bool{false, true} {
		for _, kind := range []string{"courses", "topics"} {
			path := "/v1/" + kind + "?search=property+long&limit=1&cursor="
			count := 0
			for pages := 0; ; pages++ {
				if pages > 8 {
					t.Fatal("long-key traversal did not finish")
				}
				page := h.page(t, path, public)
				count += len(page.Items)
				if page.Next == "" {
					break
				}
				path = "/v1/" + kind + "?search=property+long&limit=1&cursor=" + url.QueryEscape(page.Next)
			}
			expected := 3
			if kind == "topics" && !public {
				expected = 4
			}
			if count != expected {
				t.Error("short and long branches lost a row", kind, count)
			}
		}
	}
	label := "oversized-" + uuid.NewString()
	for _, name := range []string{label + strings.Repeat("x", domain.MaxCatalogCursorBytes), label + "z"} {
		if _, err := store.CreateCourse(t.Context(), domain.Course{
			Name:      name,
			Slug:      uuid.NewString(),
			CreatedBy: cursorActor,
			Status:    domain.StatusDraft,
		}); err != nil {
			t.Fatal("new index broke a previously valid write", err)
		}
	}
	response := h.request(t, "/v1/courses?cursor=&limit=1&search="+label, false)
	if response.Code != http.StatusUnprocessableEntity {
		t.Error("oversized cursor must fail, not truncate the key", response.Code)
	}
	if response = h.request(t, "/v1/courses?limit=1&search="+label, false); response.Code != http.StatusOK {
		t.Error("legacy reading of a large key stopped working")
	}
}

func (h cursorHTTPFixture) request(t *testing.T, path string, public bool) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil).WithContext(t.Context())
	if !public {
		r.Header.Set("Authorization", "Bearer "+h.token)
		r.Header.Set("X-User-ID", cursorActor)
		r.Header.Set("X-User-Roles", "admin")
	}
	response := httptest.NewRecorder()
	h.mux.ServeHTTP(response, r)
	if response.Header().Get("Cache-Control") != cursorCacheControl {
		t.Error("catalog response is cacheable")
	}

	return response
}

func (h cursorHTTPFixture) page(t *testing.T, path string, public bool) cursorPageBody {
	t.Helper()
	response := h.request(t, path, public)
	var page cursorPageBody
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || response.Code != http.StatusOK || page.Items == nil {
		t.Fatal("invalid cursor page", response.Code, err, response.Body.String())
	}

	return page
}

func cursorRoutes() []struct{ kind, parentKey, parent string } {
	return []struct{ kind, parentKey, parent string }{
		{kind: "universities"},
		{kind: "programs"}, {
			kind:      "programs",
			parentKey: "university_id",
			parent:    cursorUniversity,
		},
		{kind: "courses"}, {
			kind:      "courses",
			parentKey: "program_id",
			parent:    cursorProgram,
		},
		{kind: "topics"}, {
			kind:      "topics",
			parentKey: "course_id",
			parent:    cursorCourse,
		},
	}
}

func testCursorHTTPParity(t *testing.T, h cursorHTTPFixture) {
	t.Helper()
	for _, public := range []bool{false, true} {
		for _, route := range cursorRoutes() {
			query := url.Values{"search": {"property"}, "limit": {"200"}}
			if route.parent != "" {
				query.Set(route.parentKey, route.parent)
			}
			path := "/v1/" + route.kind + "?"
			legacy := h.request(t, path+query.Encode(), public)
			var expected []json.RawMessage
			if err := json.Unmarshal(legacy.Body.Bytes(), &expected); err != nil || legacy.Code != http.StatusOK || len(expected) < 100 {
				t.Fatal("invalid legacy fixture", err)
			}
			query.Set("cursor", "")
			query.Set("limit", "7")
			var actual []json.RawMessage
			seen := make(map[string]bool)
			for pages := 0; ; pages++ {
				if pages > 30 {
					t.Fatal("cursor traversal did not terminate")
				}
				page := h.page(t, path+query.Encode(), public)
				if len(page.Items) > 7 {
					t.Error("sentinel leaked into response")
				}
				for _, data := range page.Items {
					var item cursorItem
					if err := json.Unmarshal(data, &item); err != nil {
						t.Fatal(err)
					}
					if seen[item.ID] {
						t.Error("cursor repeated a row", route.kind, item.ID)
					}
					seen[item.ID] = true
				}
				actual = append(actual, page.Items...)
				if page.Next == "" {
					break
				}
				if query.Get("cursor") == "" {
					mismatch := url.Values{"cursor": {page.Next}, "search": {"different"}}
					if h.request(t, path+mismatch.Encode(), public).Code != http.StatusBadRequest {
						t.Error("cursor filter binding missing")
					}
					if route.parent != "" {
						mismatch.Set("search", "property")
						mismatch.Set(route.parentKey, uuid.NewString())
						if h.request(t, path+mismatch.Encode(), public).Code != http.StatusBadRequest {
							t.Error("cursor parent binding missing")
						}
					}
					access := url.Values{"cursor": {page.Next}, "search": {"property"}}
					if route.parent != "" {
						access.Set(route.parentKey, route.parent)
					}
					if h.request(t, path+access.Encode(), !public).Code != http.StatusBadRequest {
						t.Error("cursor access binding missing")
					}
				}
				query.Set("cursor", page.Next)
			}
			if !reflect.DeepEqual(actual, expected) {
				t.Error("keyset changed legacy rows", route.kind, route.parent, public, len(actual), len(expected))
			}
		}
	}
}

func testCursorMutations(t *testing.T, h cursorHTTPFixture, store *Postgres) {
	t.Helper()
	path := "/v1/courses?cursor=&search=property&limit=7&program_id=" + cursorProgram
	first := h.page(t, path, true)
	var anchor cursorItem
	if err := json.Unmarshal(first.Items[len(first.Items)-1], &anchor); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteCourse(t.Context(), anchor.ID, cursorActor); err != nil {
		t.Fatal(err)
	}
	inserted, err := store.CreateCourse(t.Context(), domain.Course{
		Name:      "000 property insertion",
		Slug:      uuid.NewString(),
		ProgramID: stringPointer(cursorProgram),
		CreatedBy: cursorActor,
		Status:    domain.StatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	next := h.page(t, "/v1/courses?search=property&limit=7&program_id="+cursorProgram+"&cursor="+url.QueryEscape(first.Next), true)
	for _, data := range next.Items {
		var item cursorItem
		if err := json.Unmarshal(data, &item); err != nil {
			t.Fatal(err)
		}
		if item.ID == inserted.ID {
			t.Error("insertion before position shifted traversal")
		}
		for _, previous := range first.Items {
			if string(data) == string(previous) {
				t.Error("deleted anchor repeated a row")
			}
		}
	}
}

func testCursorAncestorVisibility(t *testing.T, h cursorHTTPFixture, store *Postgres) {
	t.Helper()
	marker := "parents-" + uuid.NewString()
	root, err := store.CreateTopic(t.Context(), domain.Topic{
		CourseID:   stringPointer(cursorCourse),
		Title:      marker + " root",
		Slug:       uuid.NewString(),
		OrderIndex: 1000001,
		Status:     domain.StatusActive,
		Difficulty: "basic",
		CreatedBy:  cursorActor,
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := store.CreateTopic(t.Context(), domain.Topic{
		CourseID:      stringPointer(cursorCourse),
		ParentTopicID: &root.ID,
		Title:         marker + " child",
		Slug:          uuid.NewString(),
		OrderIndex:    -1,
		Status:        domain.StatusActive,
		Difficulty:    "basic",
		CreatedBy:     cursorActor,
	})
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/topics?cursor=&course_id=" + cursorCourse + "&search=" + marker
	page := h.page(t, path, true)
	if len(page.Items) != 2 || !strings.Contains(string(page.Items[0]), child.ID) {
		t.Fatal("late root hid an earlier child")
	}
	if _, err = store.ChangeTopicStatus(t.Context(), root.ID, domain.StatusHidden, cursorActor); err != nil {
		t.Fatal(err)
	}
	if got := h.page(t, path, true); len(got.Items) != 0 {
		t.Error("hidden topic ancestor leaked")
	}
	if _, err = store.ChangeUniversityStatus(t.Context(), cursorUniversity, domain.StatusHidden, cursorActor); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"programs", "courses", "topics"} {
		if got := h.page(t, "/v1/"+kind+"?cursor=&search=property", true); len(got.Items) != 0 {
			t.Error("hidden university ancestor leaked", kind)
		}
	}
	if _, err = store.ChangeUniversityStatus(t.Context(), cursorUniversity, domain.StatusActive, cursorActor); err != nil {
		t.Fatal(err)
	}
}

func testCursorDeepPage(t *testing.T, f *cursorFixture, store *Postgres) {
	t.Helper()
	for _, reader := range []*Postgres{store, store.PublicReads()} {
		for _, tc := range cursorCases(reader) {
			position, err := tc.position(t.Context(), 95000)
			if err != nil {
				t.Fatal(err)
			}
			legacy, err := tc.load(t.Context(), domain.ListOptions{
				Limit:  20,
				Offset: 95000,
			})
			if err != nil {
				t.Fatal(err)
			}
			options := domain.ListOptions{
				Limit:      20,
				CursorPage: true,
				After:      &position,
			}
			items, err := tc.load(t.Context(), options)
			if err != nil || len(items) != 21 || !reflect.DeepEqual(items[:20], legacy) {
				t.Fatal("deep keyset differs from offset", tc.name, err)
			}
			query, _ := tc.statement(options).Sql()
			if strings.Contains(query, "OFFSET") {
				t.Error("keyset contains OFFSET", tc.name)
			}
			plan := cursorExplain(t, f, tc.statement(options))
			if !cursorPlanHasBoundary(plan) {
				t.Error("keyset lacks index boundary", tc.name)
			}
		}
	}
}

func cursorPlanHasBoundary(plan cursorPlan) bool {
	if plan.Index != "" && strings.Contains(plan.Condition, ">") {
		return true
	}
	for _, child := range plan.Plans {
		if cursorPlanHasBoundary(child) {
			return true
		}
	}

	return false
}

func testCursorDenseTies(t *testing.T, f *cursorFixture, store *Postgres) {
	t.Helper()
	for _, query := range []string{
		"UPDATE universities SET status='draft', name='Same name'",
		"UPDATE programs SET status='draft', name='Same name'",
		"UPDATE courses SET name='Same name'",
		"UPDATE topics SET order_index=0, title='Same title'",
		"ANALYZE universities", "ANALYZE programs", "ANALYZE courses", "ANALYZE topics",
	} {
		if _, err := f.pool.Exec(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range cursorCases(store) {
		position, err := tc.position(t.Context(), 95000)
		if err != nil {
			t.Fatal(err)
		}
		options := domain.ListOptions{
			Limit:      20,
			CursorPage: true,
			After:      &position,
		}
		plan := cursorExplain(t, f, tc.statement(options))
		if !cursorPlanHasFullBoundary(plan) {
			t.Error("dense ties did not use the full index boundary", tc.name)
		}
		legacy, err := tc.load(t.Context(), domain.ListOptions{
			Limit:  20,
			Offset: 95000,
		})
		if err != nil {
			t.Fatal(err)
		}
		items, err := tc.load(t.Context(), options)
		if err != nil || len(items) != 21 || !reflect.DeepEqual(items[:20], legacy) {
			t.Error("dense ties changed page", tc.name, err)
		}
	}
}

func cursorPlanHasFullBoundary(plan cursorPlan) bool {
	if plan.Index != "" && strings.Contains(plan.Condition, "ROW(") && strings.Contains(plan.Condition, "id") && strings.Contains(plan.Condition, ">") {
		return true
	}
	for _, child := range plan.Plans {
		if cursorPlanHasFullBoundary(child) {
			return true
		}
	}

	return false
}

func testCursorSparseParent(t *testing.T, f *cursorFixture, store *Postgres) {
	t.Helper()
	for _, query := range []string{
		`UPDATE programs SET university_id='11000000-0000-4000-8000-000000000002' WHERE id IN
		 (SELECT ('22000000-0000-4000-8000-' || lpad((n*100)::text,12,'0'))::uuid FROM generate_series(1,1000)n)`,
		`UPDATE courses SET program_id='22000000-0000-4000-8000-000000000002' WHERE id IN
		 (SELECT ('33000000-0000-4000-8000-' || lpad((n*100)::text,12,'0'))::uuid FROM generate_series(1,1000)n)`,
		`UPDATE topics SET course_id='33000000-0000-4000-8000-000000000002' WHERE id IN
		 (SELECT ('44000000-0000-4000-8000-' || lpad((n*100)::text,12,'0'))::uuid FROM generate_series(1,1000)n)`,
		"ANALYZE programs", "ANALYZE courses", "ANALYZE topics",
	} {
		if _, err := f.pool.Exec(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	cases := cursorCasesForParents(store, "11000000-0000-4000-8000-000000000002", "22000000-0000-4000-8000-000000000002", "33000000-0000-4000-8000-000000000002")
	for _, index := range []int{2, 4, 6} {
		tc := cases[index]
		position, err := tc.position(t.Context(), 500)
		if err != nil {
			t.Fatal(err)
		}
		options := domain.ListOptions{
			Limit:      20,
			CursorPage: true,
			After:      &position,
		}
		plan := cursorExplain(t, f, tc.statement(options))
		if !cursorPlanHasParentBoundary(plan) {
			t.Error("sparse parent lacks composite boundary", tc.name)
		}
		items, err := tc.load(t.Context(), options)
		if err != nil || len(items) != 21 {
			t.Error("sparse parent page failed", tc.name, err)
		}
	}
}

func cursorPlanHasParentBoundary(plan cursorPlan) bool {
	if strings.Contains(plan.Index, "parent_cursor_idx") && strings.Contains(plan.Condition, "id") && strings.Contains(plan.Condition, ">") {
		return true
	}
	for _, child := range plan.Plans {
		if cursorPlanHasParentBoundary(child) {
			return true
		}
	}

	return false
}

func testCursorMigrationRetry(t *testing.T) {
	t.Helper()
	f := newCursorFixture(t, false)
	db := stdlib.OpenDB(*f.pool.Config().ConnConfig)
	defer func() { _ = db.Close() }()
	provider, providerErr := goose.NewProvider(goose.DialectPostgres, db, os.DirFS("../../migrations"),
		goose.WithAllowOutofOrder(true), goose.WithExcludeVersions([]int64{202609040001}))
	if providerErr != nil {
		t.Fatal(providerErr)
	}
	migrate := func() error {
		_, upErr := provider.UpTo(t.Context(), 202612050001)

		return upErr
	}
	if err := migrate(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), "DELETE FROM goose_db_version WHERE version_id=202612050001"); err != nil {
		t.Fatal(err)
	}
	if err := migrate(); err != nil {
		t.Fatal("existing valid indexes rejected", err)
	}
	if _, err := f.pool.Exec(t.Context(), `DROP STATISTICS courses_cursor_key_size;
CREATE STATISTICS courses_cursor_key_size ON (length(name)) FROM courses;
DELETE FROM goose_db_version WHERE version_id=202612050001`); err != nil {
		t.Fatal(err)
	}
	if err := migrate(); err == nil || !strings.Contains(err.Error(), "unexpected definition") {
		t.Fatal("wrong expression statistics accepted", err)
	}
	if _, err := f.pool.Exec(t.Context(), "DROP STATISTICS courses_cursor_key_size"); err != nil {
		t.Fatal(err)
	}
	if err := migrate(); err != nil {
		t.Fatal("statistics retry failed", err)
	}
	if _, err := f.pool.Exec(t.Context(), "DROP INDEX courses_cursor_idx; CREATE INDEX courses_cursor_idx ON courses (id); DELETE FROM goose_db_version WHERE version_id=202612050001"); err != nil {
		t.Fatal(err)
	}
	if err := migrate(); err == nil || !strings.Contains(err.Error(), "unexpected definition") {
		t.Fatal("wrong index accepted", err)
	}
	if _, err := f.pool.Exec(t.Context(), "DROP INDEX courses_cursor_idx"); err != nil {
		t.Fatal(err)
	}
	createInvalidCursorIndex(t, f)
	if err := migrate(); err == nil || !strings.Contains(err.Error(), "unexpected definition") {
		t.Fatal("invalid index accepted", err)
	}
	var applied bool
	if err := f.pool.QueryRow(t.Context(), "SELECT EXISTS (SELECT 1 FROM goose_db_version WHERE version_id=202612050001 AND is_applied)").Scan(&applied); err != nil || applied {
		t.Fatal("failed migration recorded as applied", err)
	}
	if _, err := f.pool.Exec(t.Context(), "DROP INDEX CONCURRENTLY courses_cursor_idx"); err != nil {
		t.Fatal(err)
	}
	if err := migrate(); err != nil {
		t.Fatal("retry failed", err)
	}
	if _, err := provider.Down(t.Context()); err != nil {
		t.Fatal(err)
	}
	var indexes int
	if err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM pg_indexes WHERE schemaname=$1 AND indexname LIKE '%cursor_idx'", f.schema).Scan(&indexes); err != nil || indexes != 0 {
		t.Fatal("rollback left cursor indexes", err)
	}
	var statistics int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM pg_statistic_ext
WHERE stxnamespace=$1::regnamespace AND stxname LIKE '%_cursor_key_size'`, f.schema).Scan(&statistics); err != nil || statistics != 0 {
		t.Fatal("rollback left cursor statistics", err)
	}
}

func createInvalidCursorIndex(t *testing.T, f *cursorFixture) {
	t.Helper()
	createInvalidCatalogIndex(t, f, "courses", "courses_cursor_idx",
		"CREATE INDEX CONCURRENTLY courses_cursor_idx ON courses (name,id) WHERE deleted_at IS NULL AND octet_length(name) <= 1024")
}

func createInvalidCatalogIndex(t *testing.T, f *cursorFixture, table, index, statement string) {
	t.Helper()
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err = tx.Exec(t.Context(), "LOCK "+pgx.Identifier{table}.Sanitize()+" IN ROW EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	config := f.pool.Config().ConnConfig.Copy()
	config.RuntimeParams["lock_timeout"] = "250ms"
	builder, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = builder.Close(context.Background()) }()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err = builder.Exec(ctx, statement)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != lockNotAvailableCode {
		t.Fatal("concurrent build did not stop on the server", err)
	}
	if err = tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	var valid bool
	if err = f.pool.QueryRow(t.Context(), "SELECT indisvalid FROM pg_index WHERE indexrelid=$1::regclass", index).Scan(&valid); err != nil || valid {
		t.Fatal("expected an invalid cursor index", err)
	}
}
