package repository

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/overmindv/entities/internal/domain"
)

//nolint:paralleltest // Проверки большого набора выполняются последовательно.
func TestCatalogSearchIndexRowsAndCursors(t *testing.T) {
	f := newSearchFixture(t, 10000)
	before := make(map[string][]string)
	for _, indexed := range []bool{false, true} {
		if indexed {
			setSearchIndexes(t, f, searchCombinedPhase)
		}
		for _, public := range []bool{false, true} {
			reader := New(f.pool)
			if public {
				reader = reader.PublicReads()
			}
			for _, tc := range cursorCases(reader) {
				position, positionErr := tc.position(t.Context(), 4)
				if positionErr != nil || position.ID == "" {
					t.Fatal("missing cursor position", tc.name, positionErr)
				}
				for _, needle := range append(searchNeedles(), searchInjectionNeedle) {
					for _, mode := range []string{searchLegacyMode, searchCursorMode, searchAfterMode} {
						options := domain.ListOptions{
							Search:     needle,
							Limit:      20,
							CursorPage: mode != searchLegacyMode,
						}
						if mode == searchAfterMode {
							options.After = &position
						}
						ids, loadErr := tc.load(t.Context(), options)
						if loadErr != nil {
							t.Fatal(tc.name, mode, loadErr)
						}
						key := fmt.Sprintf("%t/%s/%s/%s", public, tc.name, mode, needle)
						if !indexed {
							before[key] = ids
						} else if !reflect.DeepEqual(ids, before[key]) {
							t.Fatal("index changed search rows or order", key)
						}
					}
				}
			}
		}
	}
	if _, err := f.pool.Exec(t.Context(), "UPDATE universities SET status='hidden' WHERE id=$1", cursorUniversity); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cursorCases(New(f.pool).PublicReads()) {
		for _, keyset := range []bool{false, true} {
			if tc.name == string(domain.CatalogUniversities) {
				continue
			}
			if tc.name == string(domain.CatalogPrograms)+"/"+cursorUniversity ||
				tc.name == string(domain.CatalogCourses)+"/"+cursorProgram ||
				tc.name == string(domain.CatalogTopics)+"/"+cursorCourse {
				ids, loadErr := tc.load(t.Context(), domain.ListOptions{
					Search:     searchCommonNeedle,
					Limit:      20,
					CursorPage: keyset,
				})
				if loadErr != nil || len(ids) != 0 {
					t.Fatal("hidden university leaked through indexed search", tc.name, loadErr)
				}
			}
		}
	}
}
