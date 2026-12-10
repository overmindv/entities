package repository

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/overmindv/entities/internal/domain"
)

const (
	cursorSparseUniversity = "11000000-0000-4000-8000-000000000002"
	cursorSparseProgram    = "22000000-0000-4000-8000-000000000002"
	cursorSparseCourse     = "33000000-0000-4000-8000-000000000002"
)

type sparseCursorCase struct {
	page         cursorBenchCase
	table        string
	parentColumn string
	parent       string
	initial      string
	prefix       string
	keys         []string
}

func sparseCursorCases(store *Postgres) []sparseCursorCase {
	pages := cursorCasesForParents(store, cursorSparseUniversity, cursorSparseProgram, cursorSparseCourse)

	return []sparseCursorCase{
		{
			page:         pages[2],
			table:        "programs",
			parentColumn: "university_id",
			parent:       cursorSparseUniversity,
			initial:      cursorUniversity,
			prefix:       "22000000-0000-4000-8000-",
			keys:         []string{"name", "id"},
		},
		{
			page:         pages[4],
			table:        "courses",
			parentColumn: "program_id",
			parent:       cursorSparseProgram,
			initial:      cursorProgram,
			prefix:       "33000000-0000-4000-8000-",
			keys:         []string{"name", "id"},
		},
		{
			page:         pages[6],
			table:        "topics",
			parentColumn: "course_id",
			parent:       cursorSparseCourse,
			initial:      cursorCourse,
			prefix:       "44000000-0000-4000-8000-",
			keys:         []string{"order_index", "title", "id"},
		},
	}
}

func setSparseCursorParent(tb testing.TB, f *cursorFixture, tc sparseCursorCase, count int) {
	tb.Helper()
	table := pgx.Identifier{tc.table}.Sanitize()
	column := pgx.Identifier{tc.parentColumn}.Sanitize()
	if _, err := f.pool.Exec(tb.Context(), "UPDATE "+table+" SET "+column+"=$1 WHERE "+column+"=$2", tc.initial, tc.parent); err != nil {
		tb.Fatal(err)
	}
	query := "UPDATE " + table + " SET " + column + "=$1 WHERE id IN (SELECT ($2||lpad((n*$3)::text,12,'0'))::uuid FROM generate_series(1,$4)n)"
	if result, err := f.pool.Exec(tb.Context(), query, tc.parent, tc.prefix, 100000/count, count); err != nil || result.RowsAffected() != int64(count) {
		tb.Fatal("incomplete sparse fixture", tc.table, err)
	}
}

func sparseCursorIDs(tc sparseCursorCase, count int) []string {
	ids := make([]string, 21)
	for i := range ids {
		ids[i] = fmt.Sprintf("%s%012d", tc.prefix, (count/2+i+1)*(100000/count))
	}

	return ids
}

func sparseCursorScanRows(plan cursorPlan) float64 {
	var rows float64
	if plan.Index != "" || plan.Node == "Seq Scan" {
		rows = (plan.Rows + plan.Filtered) * plan.Loops
	}
	for _, child := range plan.Plans {
		rows += sparseCursorScanRows(child)
	}

	return rows
}

func sparseCursorIndexes(plan cursorPlan) []string {
	var indexes []string
	if plan.Index != "" {
		indexes = append(indexes, plan.Index)
	}
	for _, child := range plan.Plans {
		indexes = append(indexes, sparseCursorIndexes(child)...)
	}

	return indexes
}

func BenchmarkCatalogSparseParentPlans(b *testing.B) {
	f := newCursorFixture(b, true)
	config := f.pool.Config().Copy()
	config.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(b.Context(), config)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(pool.Close)
	f.pool = pool
	if err = f.migrate(b.Context(), "../../migrations"); err != nil {
		b.Fatal(err)
	}
	var settings json.RawMessage
	if err = f.pool.QueryRow(b.Context(), `SELECT jsonb_object_agg(name,setting) FROM pg_settings
		WHERE name=ANY($1)`, []string{"server_version", "default_statistics_target", "plan_cache_mode", "random_page_cost", "seq_page_cost", "work_mem", "effective_cache_size"}).Scan(&settings); err != nil {
		b.Fatal(err)
	}
	for _, phase := range []string{"ordered", "dense", "dense-rare"} {
		count := 1000
		if phase == "dense" {
			f.denseKeys(b)
		}
		if phase == "dense-rare" {
			count = 100
		}
		for _, tc := range sparseCursorCases(New(f.pool)) {
			setSparseCursorParent(b, f, tc, count)
			f.pool.Reset()
			position, positionErr := tc.page.position(b.Context(), count/2)
			if positionErr != nil {
				b.Fatal(positionErr)
			}
			options := domain.ListOptions{
				Limit:      20,
				CursorPage: true,
				After:      &position,
			}
			statement := tc.page.statement(options)
			query, args := statement.Sql()
			for round := range 12 {
				if _, err = f.pool.Exec(b.Context(), "ANALYZE "+pgx.Identifier{tc.table}.Sanitize()); err != nil {
					b.Fatal(err)
				}
				var statistics json.RawMessage
				if err = f.pool.QueryRow(b.Context(), `SELECT jsonb_agg(jsonb_build_object('column',attname,
					'null_frac',null_frac,'n_distinct',n_distinct,'correlation',correlation,
					'most_common_vals',most_common_vals::text,'most_common_freqs',to_jsonb(most_common_freqs),
					'histogram_bounds',histogram_bounds::text) ORDER BY attname)
					FROM pg_stats WHERE schemaname=$1 AND tablename=$2`, f.schema, tc.table).Scan(&statistics); err != nil {
					b.Fatal(err)
				}
				b.Run(fmt.Sprintf("%s/%s/analyze-%02d", phase, tc.table, round), func(b *testing.B) {
					if b.N != 1 && b.N != 20 {
						b.Fatal("sparse plan comparison requires -benchtime=20x")
					}
					ids, loadErr := tc.page.load(b.Context(), options)
					if loadErr != nil || !reflect.DeepEqual(ids, sparseCursorIDs(tc, count)) {
						b.Fatal("sparse page differs from exact fixture IDs", loadErr)
					}
					before := searchPreparedCounts(b, f, statement)
					samples := make([]time.Duration, b.N)
					b.ReportAllocs()
					b.ResetTimer()
					for i := range b.N {
						started := time.Now()
						if _, loadErr = tc.page.load(b.Context(), options); loadErr != nil {
							b.Fatal(loadErr)
						}
						samples[i] = time.Since(started)
					}
					b.StopTimer()
					cursorSamples(b, samples)
					after := searchPreparedCounts(b, f, statement)
					if after.Name != before.Name || after.Custom-before.Custom+after.Generic-before.Generic != int64(b.N) {
						b.Fatal("prepared execution count differs from measurements")
					}
					plan := searchExplainPrepared(b, f, statement, after)
					explained := searchPreparedCounts(b, f, statement)
					if explained.Name != after.Name || explained.Custom-after.Custom+explained.Generic-after.Generic != 1 {
						b.Fatal("EXPLAIN did not use the measured prepared statement")
					}
					var parsed []struct {
						Plan      cursorPlan
						Execution float64 `json:"Execution Time"`
					}
					if err := json.Unmarshal(plan, &parsed); err != nil || len(parsed) != 1 {
						b.Fatal("invalid sparse plan", err)
					}
					indexes := sparseCursorIndexes(parsed[0].Plan)
					b.ReportMetric(sparseCursorScanRows(parsed[0].Plan), "scan-rows")
					record, marshalErr := json.Marshal(struct {
						Phase          string
						Table          string
						Round          int
						Iterations     int
						ParentIndex    bool
						ScopedBoundary bool
						Settings       json.RawMessage
						Query          string
						Args           []any
						Statistics     json.RawMessage
						Plan           json.RawMessage
						Before         searchPlanCounts
						After          searchPlanCounts
						Explained      searchPlanCounts
					}{
						Phase:          phase,
						Table:          tc.table,
						Round:          round,
						Iterations:     b.N,
						ParentIndex:    strings.Contains(strings.Join(indexes, ","), "parent_cursor_idx"),
						ScopedBoundary: cursorPlanHasParentBoundary(parsed[0].Plan, tc),
						Settings:       settings,
						Query:          query,
						Args:           args,
						Statistics:     statistics,
						Plan:           plan,
						Before:         before,
						After:          after,
						Explained:      explained,
					})
					if marshalErr != nil {
						b.Fatal(marshalErr)
					}
					b.Logf("SPARSE_PLAN %s", record)
				})
			}
		}
	}
}
