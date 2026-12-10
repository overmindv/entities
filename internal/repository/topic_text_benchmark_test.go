package repository

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	pg "github.com/go-jet/jet/v2/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
	db "github.com/overmindv/entities/internal/adapter/postgres"
	"github.com/overmindv/entities/internal/domain"
)

const topicTextIndexedPhase = "split"

func BenchmarkTopicTextIndexes(b *testing.B) {
	for _, mixed := range []bool{false, true} {
		dataset := "short"
		if mixed {
			dataset = "mixed"
		}
		b.Run(dataset, func(b *testing.B) {
			f := newTopicTextFixture(b)
			config := f.pool.Config().Copy()
			config.MaxConns = 1
			pool, err := pgxpool.NewWithConfig(b.Context(), config)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(pool.Close)
			f.pool = pool
			seedTopicText(b, f, 100000, mixed)
			expected := make(map[string][]string)
			for _, phase := range []string{searchBaselinePhase, topicTextIndexedPhase} {
				topicTextExec(b, f, "VACUUM (ANALYZE, INDEX_CLEANUP ON) topics")
				if phase == topicTextIndexedPhase {
					if err := f.migrate(b.Context(), "../../migrations"); err != nil {
						b.Fatal(err)
					}
				}
				f.pool.Reset()
				var bytes int64
				if err := f.pool.QueryRow(b.Context(), `SELECT coalesce(sum(pg_relation_size(indexrelid)),0)
					FROM pg_index WHERE indrelid='topics'::regclass`).Scan(&bytes); err != nil {
					b.Fatal(err)
				}
				b.Logf("TOPIC_INDEX phase=%s bytes=%d", phase, bytes)
				for _, public := range []bool{false, true} {
					store, scope := New(f.pool), searchAdminScope
					if public {
						store, scope = store.PublicReads(), searchPublicScope
					}
					for _, parent := range []string{"", cursorCourse} {
						for _, mode := range []string{"offset-first", "offset-deep", "cursor-first", "cursor-deep"} {
							key := scope + "/" + parent + "/" + mode
							options := domain.ListOptions{
								Limit:      20,
								CursorPage: strings.HasPrefix(mode, "cursor"),
							}
							if strings.HasSuffix(mode, "deep") {
								if options.CursorPage {
									position, err := searchPosition(b.Context(), f, "topics/"+parent, "44000000-0000-4000-8000-000000095000")
									if err != nil {
										b.Fatal(err)
									}
									options.After = &position
								} else {
									options.Offset = 95000
								}
							}
							statement := topicTextRead(store, parent, options, phase == searchBaselinePhase)
							b.Run(phase+"/"+key, func(b *testing.B) {
								items := topicTextLoad(b, f, statement)
								if len(items) != 20 && len(items) != 21 {
									b.Fatal("incomplete benchmark page")
								}
								if phase == searchBaselinePhase {
									expected[key] = items
								} else if !reflect.DeepEqual(expected[key], items) {
									b.Fatal("new index or query changed page order")
								}
								before := searchPreparedCounts(b, f, statement)
								samples := make([]time.Duration, b.N)
								b.ReportAllocs()
								b.ResetTimer()
								for i := range b.N {
									started := time.Now()
									topicTextLoad(b, f, statement)
									samples[i] = time.Since(started)
								}
								b.StopTimer()
								cursorSamples(b, samples)
								b.ReportMetric(float64(bytes), "index-bytes")
								after := searchPreparedCounts(b, f, statement)
								if after.Name != before.Name || after.Custom-before.Custom+after.Generic-before.Generic != int64(b.N) {
									b.Fatal("prepared statement count differs from measured operations")
								}
								plan := searchExplainPrepared(b, f, statement, after)
								record, err := json.Marshal(struct {
									Key    string
									Plan   json.RawMessage
									Before searchPlanCounts
									After  searchPlanCounts
								}{phase + "/" + key, plan, before, after})
								if err != nil {
									b.Fatal(err)
								}
								b.Logf("TOPIC_PLAN %s", record)
							})
						}
					}
				}
				benchmarkTopicTextWrites(b, f, phase)
			}
		})
	}
}

func topicTextRead(store *Postgres, parent string, options domain.ListOptions, baseline bool) pg.Statement {
	if baseline && store.publicReads && parent == "" && !options.CursorPage {
		// SQL исходного публичного списка до разделения коротких и длинных ключей.
		t := topics

		return catalogPage(publicTopics.SELECT(topicColumns(t)).
			WHERE(catalogFilter(t.DeletedAt, t.Status, t.Title, options)).
			ORDER_BY(t.OrderIndex.ASC(), t.Title.ASC(), t.ID.ASC()), options)
	}

	return store.topicPage(parent, options)
}

func topicTextLoad(tb testing.TB, f *cursorFixture, statement pg.Statement) []string {
	tb.Helper()
	rows, err := db.Query(tb.Context(), f.pool, statement)
	if err != nil {
		tb.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		item, scanErr := scanTopic(rows)
		if scanErr != nil {
			tb.Fatal(scanErr)
		}
		ids = append(ids, item.ID)
	}
	if err = rows.Err(); err != nil {
		tb.Fatal(err)
	}

	return ids
}

func benchmarkTopicTextWrites(b *testing.B, f *cursorFixture, phase string) {
	b.Helper()
	for _, update := range []bool{false, true} {
		query, operation := `INSERT INTO topics(title,slug,status,created_by,updated_by)
			SELECT 'Written '||n,'written-'||n,'active',$1,$1 FROM generate_series(1,100) AS n`, "insert100"
		if update {
			query, operation = `UPDATE topics SET title=title||' changed',updated_by=$1
				WHERE id IN (SELECT id FROM topics ORDER BY id LIMIT 100)`, "update100"
		}
		b.Run(phase+"/"+operation, func(b *testing.B) {
			samples := make([]time.Duration, b.N)
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				b.StopTimer()
				tx, err := f.pool.Begin(b.Context())
				if err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				started := time.Now()
				result, writeErr := tx.Exec(b.Context(), query, cursorActor)
				samples[i] = time.Since(started)
				b.StopTimer()
				rollbackErr := tx.Rollback(context.Background())
				if writeErr != nil || rollbackErr != nil || result.RowsAffected() != 100 {
					b.Fatal("incomplete write batch", writeErr, rollbackErr)
				}
				b.StartTimer()
			}
			b.StopTimer()
			cursorSamples(b, samples)
		})
	}
}
