package repository

import (
	"context"
	"encoding/json"
	"sort"
	"testing"
	"time"

	pg "github.com/go-jet/jet/v2/postgres"
	"github.com/google/uuid"
	"github.com/overmindv/entities/internal/domain"
)

type cursorBenchCase struct {
	name      string
	load      func(context.Context, domain.ListOptions) ([]string, error)
	position  func(context.Context, int) (domain.CatalogPosition, error)
	statement func(domain.ListOptions) pg.Statement
}

func cursorCases(store *Postgres) []cursorBenchCase {
	return cursorCasesForParents(store, cursorUniversity, cursorProgram, cursorCourse)
}

func cursorCasesForParents(store *Postgres, universityID, programID, courseID string) []cursorBenchCase {
	cases := []cursorBenchCase{
		makeCursorCase("universities", store.ListUniversities, store.universityPage,
			func(v domain.University) domain.CatalogPosition {
				return domain.CatalogPosition{
					Name: v.Name,
					ID:   v.ID,
				}
			}),
	}
	for _, parent := range []string{"", universityID} {
		cases = append(cases, makeCursorCase("programs/"+parent,
			func(ctx context.Context, options domain.ListOptions) ([]domain.Program, error) {
				return store.ListPrograms(ctx, parent, options)
			},
			func(options domain.ListOptions) pg.Statement { return store.programPage(parent, options) },
			func(v domain.Program) domain.CatalogPosition {
				return domain.CatalogPosition{
					Name: v.Name,
					ID:   v.ID,
				}
			}))
	}
	for _, parent := range []string{"", programID} {
		cases = append(cases, makeCursorCase("courses/"+parent,
			func(ctx context.Context, options domain.ListOptions) ([]domain.Course, error) {
				return store.ListCourses(ctx, parent, options)
			},
			func(options domain.ListOptions) pg.Statement { return store.coursePage(parent, options) },
			func(v domain.Course) domain.CatalogPosition {
				return domain.CatalogPosition{
					Name: v.Name,
					ID:   v.ID,
				}
			}))
	}
	for _, parent := range []string{"", courseID} {
		cases = append(cases, makeCursorCase("topics/"+parent,
			func(ctx context.Context, options domain.ListOptions) ([]domain.Topic, error) {
				return store.ListTopics(ctx, parent, options)
			},
			func(options domain.ListOptions) pg.Statement { return store.topicPage(parent, options) },
			func(v domain.Topic) domain.CatalogPosition {
				return domain.CatalogPosition{
					Name:       v.Title,
					ID:         v.ID,
					OrderIndex: v.OrderIndex,
				}
			}))
	}

	return cases
}

func makeCursorCase[T any](name string, load func(context.Context, domain.ListOptions) ([]T, error),
	statement func(domain.ListOptions) pg.Statement, key func(T) domain.CatalogPosition,
) cursorBenchCase {
	return cursorBenchCase{
		name: name,
		load: func(ctx context.Context, options domain.ListOptions) ([]string, error) {
			items, err := load(ctx, options)
			ids := make([]string, len(items))
			for i, item := range items {
				ids[i] = key(item).ID
			}

			return ids, err
		},
		position: func(ctx context.Context, depth int) (domain.CatalogPosition, error) {
			items, err := load(ctx, domain.ListOptions{
				Limit:  1,
				Offset: depth - 1,
			})
			if err != nil || len(items) != 1 {
				return domain.CatalogPosition{}, err
			}

			return key(items[0]), nil
		},
		statement: statement,
	}
}

func BenchmarkCatalogCursor(b *testing.B) {
	f := newCursorFixture(b, true)
	store := New(f.pool)
	for _, phase := range []string{"baseline", "indexed"} {
		if phase == "indexed" {
			if err := f.migrate(b.Context(), "../../migrations"); err != nil {
				b.Fatal(err)
			}
			f.logCursorIndexSize(b)
		}
		for _, public := range []bool{false, true} {
			reader, scope := store, "admin"
			if public {
				reader, scope = store.PublicReads(), "public"
			}
			for _, tc := range cursorCases(reader) {
				position, err := tc.position(b.Context(), 95000)
				if err != nil || position.ID == "" {
					b.Fatal("missing benchmark position", tc.name, err)
				}
				for _, keyset := range []bool{false, true} {
					options, mode := domain.ListOptions{
						Limit:  20,
						Offset: 95000,
					}, "offset"
					if keyset {
						options, mode = domain.ListOptions{
							Limit:      20,
							CursorPage: true,
							After:      &position,
						}, "cursor"
					}
					b.Run(phase+"/"+scope+"/"+tc.name+"/"+mode, func(b *testing.B) {
						for range 8 {
							if _, loadErr := tc.load(b.Context(), options); loadErr != nil {
								b.Fatal(loadErr)
							}
						}
						samples := make([]time.Duration, b.N)
						b.ResetTimer()
						for i := range b.N {
							start := time.Now()
							items, loadErr := tc.load(b.Context(), options)
							if loadErr != nil || len(items) < 20 {
								b.Fatal("incomplete benchmark page", loadErr)
							}
							samples[i] = time.Since(start)
						}
						b.StopTimer()
						cursorSamples(b, samples)
						cursorExplain(b, f, tc.statement(options))
					})
				}
			}
		}
		b.Run(phase+"/write", func(b *testing.B) {
			samples := make([]time.Duration, b.N)
			b.ResetTimer()
			for i := range b.N {
				start := time.Now()
				_, err := store.CreateCourse(b.Context(), domain.Course{
					Name:      "Write " + uuid.NewString(),
					Slug:      uuid.NewString(),
					ProgramID: stringPointer(cursorProgram),
					CreatedBy: cursorActor,
					Status:    domain.StatusDraft,
				})
				if err != nil {
					b.Fatal(err)
				}
				samples[i] = time.Since(start)
			}
			b.StopTimer()
			cursorSamples(b, samples)
		})
	}
}

func stringPointer(value string) *string { return &value }

func cursorSamples(b *testing.B, samples []time.Duration) {
	b.Helper()
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	b.ReportMetric(float64(samples[len(samples)/2].Microseconds())/1000, "p50-ms")
	b.ReportMetric(float64(samples[(len(samples)-1)*95/100].Microseconds())/1000, "p95-ms")
}

type cursorPlan struct {
	Node      string  `json:"Node Type"`
	Index     string  `json:"Index Name"`
	Condition string  `json:"Index Cond"`
	Rows      float64 `json:"Actual Rows"`
	Estimated float64 `json:"Plan Rows"`
	Loops     float64 `json:"Actual Loops"`
	Filtered  float64 `json:"Rows Removed by Filter"`
	Hits      int64   `json:"Shared Hit Blocks"`
	Reads     int64   `json:"Shared Read Blocks"`
	Plans     []cursorPlan
}

func cursorExplain(tb testing.TB, f *cursorFixture, statement pg.Statement) cursorPlan {
	tb.Helper()
	query, args := statement.Sql()
	var data []byte
	if err := f.pool.QueryRow(tb.Context(), "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+query, args...).Scan(&data); err != nil {
		tb.Fatal(err)
	}
	var plans []struct {
		Plan      cursorPlan
		Execution float64 `json:"Execution Time"`
		JIT       struct {
			Timing struct {
				Total float64
			}
		}
	}
	if err := json.Unmarshal(data, &plans); err != nil || len(plans) != 1 {
		tb.Fatal("invalid query plan", err)
	}
	var indexes []string
	var walk func(cursorPlan)
	walk = func(p cursorPlan) {
		if p.Index != "" {
			indexes = append(indexes, p.Index)
		}
		for _, child := range p.Plans {
			walk(child)
		}
	}
	walk(plans[0].Plan)
	tb.Logf("EXPLAIN custom execution=%.3fms jit=%.3fms hits=%d reads=%d indexes=%v", plans[0].Execution, plans[0].JIT.Timing.Total, plans[0].Plan.Hits, plans[0].Plan.Reads, indexes)

	return plans[0].Plan
}
