package repository

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/overmindv/entities/internal/domain"
)

func BenchmarkTopicOffsetPages(b *testing.B) {
	for _, dataset := range []topicOffsetDataset{
		{name: "short"},
		{
			name: "mixed-1",
			long: 100,
		},
		{
			name: "mixed-10",
			long: 10,
		},
		{
			name:  "dense-10",
			long:  10,
			dense: true,
		},
		{
			name: "tree-10",
			long: 10,
			tree: true,
		},
		{
			name: "wide-10",
			long: 10,
			wide: true,
		},
	} {
		b.Run(dataset.name, func(b *testing.B) {
			f := newTopicOffsetFixture(b, 100000, dataset)
			var settings json.RawMessage
			if err := f.pool.QueryRow(b.Context(), `SELECT jsonb_object_agg(name,setting) FROM pg_settings
				WHERE name=ANY($1)`, []string{"server_version", "plan_cache_mode", "jit", "work_mem", "shared_buffers", "default_statistics_target"}).Scan(&settings); err != nil {
				b.Fatal(err)
			}
			var bytes int64
			if err := f.pool.QueryRow(b.Context(), `SELECT coalesce(sum(pg_relation_size(indexrelid)),0)
				FROM pg_index WHERE indrelid='topics'::regclass`).Scan(&bytes); err != nil {
				b.Fatal(err)
			}
			expected := make(map[int][]string)
			for _, phase := range []string{"baseline", "candidate"} {
				for _, offset := range []int{0, 95000} {
					options := domain.ListOptions{
						Limit:  20,
						Offset: offset,
					}
					statement := topicOffsetCourseReference(cursorCourse, options)
					if phase == "candidate" {
						statement = publicCourseTopicPage(cursorCourse, options)
					}
					mode := "first"
					if offset != 0 {
						mode = "deep"
					}
					f.pool.Reset()
					b.Run(phase+"/"+mode, func(b *testing.B) {
						if b.N != 1 && b.N != 20 {
							b.Fatal("offset comparison requires -benchtime=20x")
						}
						items := topicTextLoad(b, f, statement)
						if len(items) != 20 {
							b.Fatal("incomplete offset page")
						}
						if phase == "baseline" {
							expected[offset] = items
						} else if !reflect.DeepEqual(expected[offset], items) {
							b.Fatal("visible IDs or full order changed")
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
							b.Fatal("prepared execution count differs from measurements")
						}
						plan := searchExplainPrepared(b, f, statement, after)
						explained := searchPreparedCounts(b, f, statement)
						if explained.Name != after.Name || explained.Custom-after.Custom+explained.Generic-after.Generic != 1 {
							b.Fatal("EXPLAIN did not use measured prepared statement")
						}
						record, err := json.Marshal(struct {
							Dataset                  string
							Phase                    string
							Mode                     string
							N                        int
							Settings                 json.RawMessage
							Plan                     json.RawMessage
							Before, After, Explained searchPlanCounts
						}{
							Dataset:   dataset.name,
							Phase:     phase,
							Mode:      mode,
							N:         b.N,
							Settings:  settings,
							Plan:      plan,
							Before:    before,
							After:     after,
							Explained: explained,
						})
						if err != nil {
							b.Fatal(err)
						}
						b.Logf("OFFSET_PLAN %s", record)
					})
				}
			}
			benchmarkTopicTextWrites(b, f, "unchanged-schema")
		})
	}
}
