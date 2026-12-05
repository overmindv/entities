package repository

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/overmindv/entities/internal/domain"
)

func TestCatalogSearchPatternParameters(t *testing.T) {
	t.Parallel()
	for input, pattern := range map[string]string{
		"": "%%", "Algorithms": "%Algorithms%", "100%": `%100\%%`, "a_b": `%a\_b%`,
		`path\name`: `%path\\name%`, `\_%`: `%\\\_\%%`, "Алгоритм": "%Алгоритм%",
		"' OR true --": "%' OR true --%", "line\nbreak": "%line\nbreak%",
	} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()
			sql, args := universities.SELECT(universities.ID).WHERE(catalogSearch(universities.Name, input)).Sql()
			if len(args) != 1 || args[0] != pattern || strings.Contains(sql, "OR true") {
				t.Fatal("search is not a literal parameter", sql, args)
			}
		})
	}
}

//nolint:paralleltest // Проверка в своей схеме выделенной PostgreSQL.
func TestCatalogLiteralSearchRegression(t *testing.T) {
	f := newCursorFixture(t, false)
	for _, name := range []string{"100% SQL", "100X SQL"} {
		if _, err := f.pool.Exec(t.Context(), `INSERT INTO universities(id,name,status,created_by,updated_by) VALUES($1,$2,'active',$3,$3)`, uuid.NewString(), name, cursorActor); err != nil {
			t.Fatal(err)
		}
	}
	items, err := New(f.pool).ListUniversities(t.Context(), domain.ListOptions{
		Search: "100%",
		Limit:  20,
	})
	if err != nil || len(items) != 1 || items[0].Name != "100% SQL" {
		t.Fatal("search must match a literal percent", len(items), err)
	}
}

//nolint:paralleltest // Все варианты делят собственную схему, не общие таблицы.
func TestCatalogLiteralSearchListsAndVisibility(t *testing.T) {
	f := newCursorFixture(t, false)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO universities(id,name,status,created_by,updated_by) VALUES($1,'PARENT','active',$2,$2)`, cursorUniversity, cursorActor)
	exec(`INSERT INTO programs(id,university_id,name,status,created_by,updated_by) VALUES($1,$2,'PARENT','active',$3,$3)`, cursorProgram, cursorUniversity, cursorActor)
	exec(`INSERT INTO courses(id,program_id,name,slug,status,created_by,updated_by) VALUES($1,$2,'PARENT','parent','active',$3,$3)`, cursorCourse, cursorProgram, cursorActor)
	records := map[string]map[string][]string{}
	for _, kind := range []string{"universities", "programs", "courses", "topics"} {
		records[kind] = map[string][]string{}
	}
	for _, name := range []string{"100% SQL", "100X SQL", "under_score", "underXscore", `path\name`, `pathXname`, `a\_%`, `aXX`, "АЛГОРИТМ", "O'Reilly", "line\nbreak"} {
		for _, kind := range []string{"universities", "programs", "courses", "topics"} {
			id := uuid.NewString()
			switch kind {
			case string(domain.CatalogUniversities):
				exec(`INSERT INTO universities(id,name,status,created_by,updated_by) VALUES($1,$2,'active',$3,$3)`, id, name, cursorActor)
			case string(domain.CatalogPrograms):
				exec(`INSERT INTO programs(id,university_id,name,status,created_by,updated_by) VALUES($1,$2,$3,'active',$4,$4)`, id, cursorUniversity, name, cursorActor)
			case string(domain.CatalogCourses):
				exec(`INSERT INTO courses(id,program_id,name,slug,status,created_by,updated_by) VALUES($1,$2,$3,$5,'active',$4,$4)`, id, cursorProgram, name, cursorActor, id)
			case string(domain.CatalogTopics):
				exec(`INSERT INTO topics(id,course_id,title,slug,status,created_by,updated_by) VALUES($1,$2,$3,$5,'active',$4,$4)`, id, cursorCourse, name, cursorActor, id)
			}
			records[kind][id] = []string{name}
		}
	}
	alias := uuid.NewString()
	exec(`INSERT INTO universities(id,name,short_name,status,created_by,updated_by) VALUES($1,'Alias','sh%rt','active',$2,$2)`, alias, cursorActor)
	records[string(domain.CatalogUniversities)][alias] = []string{"Alias", "sh%rt"}
	ancestor, child := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO topics(id,course_id,title,slug,status,created_by,updated_by) VALUES($1,$2,'ANCESTOR',$3,'active',$4,$4)`, ancestor, cursorCourse, ancestor, cursorActor)
	exec(`INSERT INTO topics(id,course_id,title,slug,parent_topic_id,status,created_by,updated_by) VALUES($1,$2,'100% child',$3,$4,'active',$5,$5)`, child, cursorCourse, child, ancestor, cursorActor)
	records[string(domain.CatalogTopics)][ancestor] = []string{"ANCESTOR"}
	records[string(domain.CatalogTopics)][child] = []string{"100% child"}
	exec(`INSERT INTO universities(id,name,status,deleted_at,created_by,updated_by) VALUES($1,'100% deleted','active',now(),$2,$2)`, uuid.NewString(), cursorActor)
	check := func(hidden bool) {
		t.Helper()
		for _, public := range []bool{false, true} {
			store := New(f.pool)
			if public {
				store = store.PublicReads()
			}
			for _, fixture := range cursorCases(store) {
				kind, _, _ := strings.Cut(fixture.name, "/")
				for _, search := range []string{"100%", "%", "_", `\`, `a\_%`, "алгоритм", "O'Reilly", "line\nbreak", "' OR true --", "sh%"} {
					want := []string{}
					if !hidden || !public || kind == string(domain.CatalogUniversities) {
						for id, names := range records[kind] {
							for _, name := range names {
								if strings.Contains(strings.ToLower(name), strings.ToLower(search)) {
									want = append(want, id)

									break
								}
							}
						}
					}
					slices.Sort(want)
					for _, cursor := range []bool{false, true} {
						got, err := fixture.load(context.Background(), domain.ListOptions{
							Search:     search,
							Limit:      100,
							Status:     "active",
							CursorPage: cursor,
						})
						if err != nil {
							t.Fatal(fixture.name, search, public, cursor, err)
						}
						slices.Sort(got)
						if !reflect.DeepEqual(got, want) {
							t.Fatal("literal search changed visibility or matches", fixture.name, search, public, cursor, hidden, got, want)
						}
					}
				}
			}
		}
	}
	check(false)
	exec(`UPDATE universities SET status='hidden' WHERE id=$1`, cursorUniversity)
	check(true)
}
