package repository

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/overmindv/entities/internal/domain"
)

func BenchmarkDenseKeysetPlans(b *testing.B) {
	benchmarkDenseKeysetPlans(b, 100000, []string{"ordered", "dense"})
}

func BenchmarkDenseKeysetLongPlans(b *testing.B) {
	benchmarkDenseKeysetPlans(b, 10000, []string{"ordered-long", "dense-long"})
}

func BenchmarkDenseKeysetMixedPlans(b *testing.B) {
	benchmarkDenseKeysetPlans(b, 10000, []string{"dense-mixed"})
}

func BenchmarkDenseKeysetWriteControl(b *testing.B) {
	for _, kind := range sparseCursorCases(New(nil)) {
		b.Run(kind.table, func(b *testing.B) {
			f := newDenseKeysetFixture(b, kind, 100000, 100)
			column := pgx.Identifier{kind.keys[len(kind.keys)-2]}.Sanitize()
			table := pgx.Identifier{kind.table}.Sanitize()
			topicTextExec(b, f, "UPDATE "+table+" SET "+column+"='Catalog '||right(id::text,12) WHERE right(id::text,12)::int<=100")
			benchmarkSearchTableWrites(b, f, "control", kind.table)
		})
	}
}

func benchmarkDenseKeysetPlans(b *testing.B, count int, datasets []string) {
	b.Helper()
	for _, kind := range sparseCursorCases(New(nil)) {
		b.Run(kind.table, func(b *testing.B) {
			f := newDenseKeysetFixture(b, kind, count, 100)
			var settings json.RawMessage
			if err := f.pool.QueryRow(b.Context(), `SELECT jsonb_object_agg(name,setting) FROM pg_settings
				WHERE name=ANY($1)`, []string{"server_version", "plan_cache_mode", "jit", "work_mem", "default_statistics_target", "random_page_cost", "effective_cache_size", "block_size"}).Scan(&settings); err != nil {
				b.Fatal(err)
			}
			for _, dataset := range datasets {
				column := pgx.Identifier{kind.keys[len(kind.keys)-2]}.Sanitize()
				table := pgx.Identifier{kind.table}.Sanitize()
				expression := "'Ordered '||lpad((right(id::text,12)::int)::text,6,'0')"
				if strings.HasPrefix(dataset, "dense") {
					expression = "'Same name'"
				}
				if strings.HasSuffix(dataset, "-long") {
					expression += "||repeat('L',4096)"
				}
				if strings.HasSuffix(dataset, "-mixed") {
					expression += fmt.Sprintf("||CASE WHEN (right(id::text,12)::int/%d)%%2=0 THEN repeat('L',4096) ELSE '' END", count/100)
				}
				query := "UPDATE " + table + " SET " + column + "=" + expression
				if kind.table == string(domain.CatalogTopics) {
					order := "right(id::text,12)::int/1000"
					if strings.HasPrefix(dataset, "dense") {
						order = "0"
					}
					query += ",order_index=" + order
				}
				topicTextExec(b, f, query)
				topicTextExec(b, f, "VACUUM (ANALYZE, INDEX_CLEANUP ON) "+table)
				for round := range 3 {
					topicTextExec(b, f, "ANALYZE "+table)
					var statistics json.RawMessage
					if err := f.pool.QueryRow(b.Context(), `SELECT jsonb_agg(to_jsonb(s) ORDER BY attname)
						FROM pg_stats s WHERE schemaname=$1 AND tablename=$2`, f.schema, kind.table).Scan(&statistics); err != nil {
						b.Fatal(err)
					}
					for _, public := range []bool{false, true} {
						if public && kind.table == string(domain.CatalogPrograms) {
							continue
						}
						store, scope := New(f.pool), searchAdminScope
						if public {
							store, scope = store.PublicReads(), searchPublicScope
						}
						for _, parent := range []string{kind.parent, kind.initial} {
							tc := kind
							tc.parent = parent
							parentName, parentCount := "rare", 100
							if parent == kind.initial {
								parentName, parentCount = "dominant", count-100
							}
							for _, place := range []struct {
								name string
								rank int
							}{
								{
									name: "start",
									rank: 1,
								},
								{
									name: "middle",
									rank: parentCount / 2,
								},
								{
									name: "end",
									rank: parentCount - 10,
								},
							} {
								stride := count / 100
								n := place.rank * stride
								if parent == kind.initial {
									n = place.rank + (place.rank-1)/(stride-1)
								}
								anchorID := fmt.Sprintf("%s%012d", tc.prefix, n)
								if strings.HasSuffix(dataset, "-mixed") {
									keys := make([]string, len(tc.keys))
									for i, key := range tc.keys {
										keys[i] = pgx.Identifier{key}.Sanitize()
									}
									query := "SELECT id::text FROM " + table + " WHERE " + pgx.Identifier{tc.parentColumn}.Sanitize() +
										"=$1::uuid ORDER BY " + strings.Join(keys, ",") + " OFFSET $2 LIMIT 1"
									if err := f.pool.QueryRow(b.Context(), query, tc.parent, place.rank-1).Scan(&anchorID); err != nil {
										b.Fatal(err)
									}
								}
								position, err := searchPosition(b.Context(), f, tc.table, anchorID)
								if err != nil {
									b.Fatal(err)
								}
								options := domain.ListOptions{
									Limit:      20,
									CursorPage: true,
									After:      &position,
								}
								reference := denseKeysetReference(store, tc, options)
								expected := denseKeysetLoad(b, f, tc, reference)
								for _, phase := range []string{searchBaselinePhase, "candidate"} {
									statement := reference
									if phase != searchBaselinePhase {
										statement = denseKeysetPage(store, tc, options)
									}
									f.pool.Reset()
									key := fmt.Sprintf("%s/%s/%s/analyze-%d/%s/%s", dataset, scope, parentName, round, place.name, phase)
									b.Run(key, func(b *testing.B) {
										if b.N != 1 && b.N != 20 {
											b.Fatal("dense comparison requires -benchtime=20x")
										}
										if !reflect.DeepEqual(expected, denseKeysetLoad(b, f, tc, statement)) {
											b.Fatal("dense plan changed complete ordered IDs")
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
											b.Fatal("dense execution count differs from measurements")
										}
										plan := searchExplainPrepared(b, f, statement, after)
										explained := searchPreparedCounts(b, f, statement)
										if explained.Name != after.Name || explained.Custom-after.Custom+explained.Generic-after.Generic != 1 {
											b.Fatal("dense EXPLAIN did not use measured statement")
										}
										var parsed []struct {
											Plan cursorPlan
										}
										if err := json.Unmarshal(plan, &parsed); err != nil || len(parsed) != 1 {
											b.Fatal("invalid dense plan", err)
										}
										b.ReportMetric(sparseCursorScanRows(parsed[0].Plan), "scan-rows")
										sql, args := statement.Sql()
										record, err := json.Marshal(struct {
											Key           string
											Table         string
											N             int
											CandidateMode string
											Query         string
											Args          []any
											Settings      json.RawMessage
											Statistics    json.RawMessage
											Plan          json.RawMessage
											Before        searchPlanCounts
											After         searchPlanCounts
											Explained     searchPlanCounts
										}{
											Key:           key,
											Table:         tc.table,
											N:             b.N,
											CandidateMode: "current",
											Query:         sql,
											Args:          args,
											Settings:      settings,
											Statistics:    statistics,
											Plan:          plan,
											Before:        before,
											After:         after,
											Explained:     explained,
										})
										if err != nil {
											b.Fatal(err)
										}
										b.Logf("DENSE_PLAN %s", record)
									})
								}
							}
						}
					}
				}
			}
		})
	}
}
