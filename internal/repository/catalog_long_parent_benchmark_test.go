package repository

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	pg "github.com/go-jet/jet/v2/postgres"
	"github.com/google/uuid"
	"github.com/overmindv/entities/internal/domain"
)

const (
	longParentIndexName  = "courses_parent_long_cursor_idx"
	longParentMixed      = "mixed"
	longParentShort      = "short"
	longParentIndexPhase = "index"
	longParentRare       = "rare"
	longParentDominant   = "dominant"
	longParentFirst      = "first"
	longParentOffset     = "offset"
	longParentInsertLong = "insert-long"
	longParentMove       = "move-parent"
	longParentSoftDelete = "soft-delete"
	longParentSameSQL    = "'Same name'"
	longParentLongSuffix = "||repeat('L',4096)"
)

func longParentCourseCase(tb testing.TB) sparseCursorCase {
	tb.Helper()
	for _, tc := range sparseCursorCases(New(nil)) {
		if tc.table == string(domain.CatalogCourses) {
			return tc
		}
	}
	tb.Fatal("course fixture is missing")

	return sparseCursorCase{}
}

func setLongParentIndex(tb testing.TB, f *cursorFixture, enabled, includeID bool) {
	tb.Helper()
	// Только индекс собственной схемы: baseline не затрагивает общую БД.
	topicTextExec(tb, f, "DROP INDEX CONCURRENTLY IF EXISTS "+longParentIndexName)
	if enabled {
		columns := "program_id"
		if includeID {
			columns += ",id"
		}
		topicTextExec(tb, f, "CREATE INDEX CONCURRENTLY "+longParentIndexName+
			" ON courses ("+columns+") WHERE deleted_at IS NULL AND octet_length(name)>1024")
	}
	f.pool.Reset()
}

func BenchmarkLongParentIndex(b *testing.B) {
	benchmarkLongParentIndex(b, 10000, []string{"long", longParentMixed, longParentShort}, false)
}

func BenchmarkLongParentIDIndex(b *testing.B) {
	benchmarkLongParentIndex(b, 10000, []string{"long"}, true)
}

func BenchmarkLongParentScale(b *testing.B) {
	benchmarkLongParentIndex(b, 100000, []string{"long"}, false)
}

func benchmarkLongParentIndex(b *testing.B, rows int, datasets []string, includeID bool) {
	b.Helper()
	for _, dataset := range datasets {
		b.Run(dataset, func(b *testing.B) {
			tc := longParentCourseCase(b)
			f := newDenseKeysetFixture(b, tc, rows, 100)
			suffix := "repeat('L',4096)"
			switch dataset {
			case longParentMixed:
				suffix = fmt.Sprintf("CASE WHEN (right(id::text,12)::int/%d)%%2=0 THEN repeat('L',4096) ELSE '' END", rows/100)
			case longParentShort:
				suffix = "''"
			}
			topicTextExec(b, f, "UPDATE courses SET name='Same name'||"+suffix)
			topicTextExec(b, f, "VACUUM (ANALYZE, INDEX_CLEANUP ON) courses")
			expected := make(map[string][]string)
			for _, enabled := range []bool{false, true} {
				phase := searchBaselinePhase
				if enabled {
					phase = longParentIndexPhase
				}
				setLongParentIndex(b, f, enabled, includeID)
				for round := range 3 {
					topicTextExec(b, f, "ANALYZE courses")
					contextData := longParentContext(b, f, dataset, phase, rows, round)
					contextLogged := false
					for _, public := range []bool{false, true} {
						store, scope := New(f.pool), searchAdminScope
						if public {
							store, scope = store.PublicReads(), searchPublicScope
						}
						for _, parent := range []string{tc.parent, tc.initial, ""} {
							kind := tc
							kind.parent = parent
							parentName, count := longParentRare, 100
							switch parent {
							case tc.initial:
								parentName, count = longParentDominant, rows-100
							case "":
								parentName, count = "global", rows
							}
							for _, place := range []string{longParentFirst, "start", "middle", "end", longParentOffset} {
								key := scope + "/" + parentName + "/" + place
								name := fmt.Sprintf("%s/analyze-%d/%s", phase, round, key)
								b.Run(name, func(b *testing.B) {
									options := longParentOptions(b, f, parent, place, count)
									statement := denseKeysetPage(store, kind, options)
									if !enabled {
										expected[key] = denseKeysetLoad(b, f, kind, statement)
									}
									f.pool.Reset()
									measureLongParent(b, f, kind, statement, expected[key], dataset+"/"+name)
									if b.N == 20 && !contextLogged {
										b.Logf("LONG_PARENT_CONTEXT %s", contextData)
										contextLogged = true
									}
								})
							}
						}
					}
				}
			}
		})
	}
}

func longParentContext(tb testing.TB, f *cursorFixture, dataset, phase string, rows, round int) []byte {
	tb.Helper()
	var settings, statistics, indexes json.RawMessage
	if err := f.pool.QueryRow(tb.Context(), `SELECT jsonb_object_agg(name,setting) FROM pg_settings
		WHERE name=ANY($1)`, []string{"server_version", "plan_cache_mode", "jit", "work_mem",
		"default_statistics_target", "random_page_cost", "effective_cache_size", "block_size"}).Scan(&settings); err != nil {
		tb.Fatal(err)
	}
	if err := f.pool.QueryRow(tb.Context(), `SELECT jsonb_agg(to_jsonb(s) ORDER BY attname)
		FROM pg_stats s WHERE schemaname=$1 AND tablename='courses'`, f.schema).Scan(&statistics); err != nil {
		tb.Fatal(err)
	}
	if err := f.pool.QueryRow(tb.Context(), `SELECT jsonb_agg(jsonb_build_object(
		'name',i.relname,'definition',pg_get_indexdef(i.oid),'valid',x.indisvalid,'ready',x.indisready) ORDER BY i.relname)
		FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
		JOIN pg_index x ON x.indrelid=c.oid JOIN pg_class i ON i.oid=x.indexrelid
		WHERE n.nspname=$1 AND c.relname='courses'`, f.schema).Scan(&indexes); err != nil {
		tb.Fatal(err)
	}
	record, err := json.Marshal(struct {
		Dataset    string
		Phase      string
		Rows       int
		Round      int
		Settings   json.RawMessage
		Statistics json.RawMessage
		Indexes    json.RawMessage
	}{
		Dataset:    dataset,
		Phase:      phase,
		Rows:       rows,
		Round:      round,
		Settings:   settings,
		Statistics: statistics,
		Indexes:    indexes,
	})
	if err != nil {
		tb.Fatal(err)
	}

	return record
}

func longParentOptions(tb testing.TB, f *cursorFixture, parent, place string, count int) domain.ListOptions {
	tb.Helper()
	options := domain.ListOptions{
		Limit:      20,
		CursorPage: place != longParentOffset,
	}
	if place == longParentFirst {
		return options
	}
	rank := 1
	switch place {
	case "middle", longParentOffset:
		rank = count / 2
	case "end":
		rank = count - 10
	}
	if place == longParentOffset {
		options.Offset = rank

		return options
	}
	var id string
	var parentArg *string
	if parent != "" {
		parentArg = &parent
	}
	query := "SELECT id::text FROM courses WHERE ($1::uuid IS NULL OR program_id=$1) ORDER BY name,id OFFSET $2 LIMIT 1"
	if err := f.pool.QueryRow(tb.Context(), query, parentArg, rank-1).Scan(&id); err != nil {
		tb.Fatal(err)
	}
	position, err := searchPosition(tb.Context(), f, string(domain.CatalogCourses), id)
	if err != nil {
		tb.Fatal(err)
	}
	options.After = &position

	return options
}

func measureLongParent(b *testing.B, f *cursorFixture, tc sparseCursorCase, statement pg.Statement, expected []string, key string) {
	b.Helper()
	if b.N != 1 && b.N != 20 {
		b.Fatal("long parent comparison requires -benchtime=20x")
	}
	if !reflect.DeepEqual(expected, denseKeysetLoad(b, f, tc, statement)) {
		b.Fatal("parent index changed complete ordered IDs", key)
	}
	before := searchPreparedCounts(b, f, statement)
	samples := make([]time.Duration, b.N)
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		started := time.Now()
		denseKeysetLoad(b, f, tc, statement)
		samples[i] = time.Since(started)
	}
	b.StopTimer()
	cursorSamples(b, samples)
	after := searchPreparedCounts(b, f, statement)
	if after.Name != before.Name || after.Custom-before.Custom+after.Generic-before.Generic != int64(b.N) {
		b.Fatal("long parent prepared count differs from measurements")
	}
	plan := searchExplainPrepared(b, f, statement, after)
	explained := searchPreparedCounts(b, f, statement)
	if explained.Name != after.Name || explained.Custom-after.Custom+explained.Generic-after.Generic != 1 {
		b.Fatal("long parent EXPLAIN did not use measured statement")
	}
	var parsed []struct {
		Plan cursorPlan
	}
	if err := json.Unmarshal(plan, &parsed); err != nil || len(parsed) != 1 {
		b.Fatal("invalid long parent plan", err)
	}
	b.ReportMetric(sparseCursorScanRows(parsed[0].Plan), "scan-rows")
	var indexBytes int64
	if err := f.pool.QueryRow(b.Context(), "SELECT COALESCE(pg_relation_size(to_regclass($1)),0)", longParentIndexName).Scan(&indexBytes); err != nil {
		b.Fatal(err)
	}
	b.ReportMetric(float64(indexBytes), "index-bytes")
	sql, args := statement.Sql()
	record, err := json.Marshal(struct {
		Key        string
		N          int
		Query      string
		Args       []any
		Plan       json.RawMessage
		Before     searchPlanCounts
		After      searchPlanCounts
		Explained  searchPlanCounts
		IndexBytes int64
	}{
		Key:        key,
		N:          b.N,
		Query:      sql,
		Args:       args,
		Plan:       plan,
		Before:     before,
		After:      after,
		Explained:  explained,
		IndexBytes: indexBytes,
	})
	if err != nil {
		b.Fatal(err)
	}
	b.Logf("LONG_PARENT_PLAN %s", record)
}

func BenchmarkLongParentWrites(b *testing.B) {
	tc := longParentCourseCase(b)
	f := newDenseKeysetFixture(b, tc, 10000, 100)
	for _, enabled := range []bool{false, true} {
		phase := searchBaselinePhase
		if enabled {
			phase = longParentIndexPhase
		}
		setLongParentIndex(b, f, enabled, false)
		for round := range 3 {
			for _, operation := range []string{"insert-short", longParentInsertLong, "update-long", longParentMove, longParentSoftDelete} {
				name := longParentSameSQL
				if operation == longParentMove || operation == longParentSoftDelete {
					name += longParentLongSuffix
				}
				topicTextExec(b, f, "UPDATE courses SET name="+name)
				topicTextExec(b, f, "VACUUM (ANALYZE, INDEX_CLEANUP ON) courses")
				b.Run(fmt.Sprintf("%s/analyze-%d/%s", phase, round, operation), func(b *testing.B) {
					if b.N != 1 && b.N != 20 {
						b.Fatal("long parent write comparison requires -benchtime=20x")
					}
					samples := make([]time.Duration, b.N)
					b.ReportAllocs()
					b.ResetTimer()
					for i := range b.N {
						b.StopTimer()
						tx, err := f.pool.Begin(b.Context())
						if err != nil {
							b.Fatal(err)
						}
						query := "UPDATE courses SET name=name||repeat('L',4096) WHERE id IN (SELECT id FROM courses ORDER BY id LIMIT 100)"
						var args []any
						switch operation {
						case "insert-short", longParentInsertLong:
							length := 0
							if operation == longParentInsertLong {
								length = 4096
							}
							query = "INSERT INTO courses(name,slug,status,program_id,created_by,updated_by) SELECT 'Write'||repeat('L',$1),$2||n,'active',$3,$4,$4 FROM generate_series(1,100)n"
							args = []any{length, uuid.NewString(), tc.parent, cursorActor}
						case longParentMove:
							query = "UPDATE courses SET program_id=$1 WHERE id IN (SELECT id FROM courses WHERE program_id=$2 ORDER BY id LIMIT 100)"
							args = []any{tc.parent, tc.initial}
						case longParentSoftDelete:
							query = "UPDATE courses SET deleted_at=now() WHERE id IN (SELECT id FROM courses ORDER BY id LIMIT 100)"
						}
						b.StartTimer()
						started := time.Now()
						_, writeErr := tx.Exec(b.Context(), query, args...)
						samples[i] = time.Since(started)
						b.StopTimer()
						rollbackErr := tx.Rollback(b.Context())
						if writeErr != nil || rollbackErr != nil {
							b.Fatal("isolated write failed", writeErr, rollbackErr)
						}
					}
					cursorSamples(b, samples)
				})
				topicTextExec(b, f, "VACUUM (ANALYZE, INDEX_CLEANUP ON) courses")
			}
		}
	}
}
