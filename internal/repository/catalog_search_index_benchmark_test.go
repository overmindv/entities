package repository

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/overmindv/entities/internal/domain"
)

func BenchmarkCatalogSearchIndexes(b *testing.B) {
	f := newSearchFixture(b, 100000)
	baseline := make(map[string][32]byte)
	positions := make(map[string][2]domain.CatalogPosition)
	for _, phase := range []string{searchBaselinePhase, searchSeparatePhase, searchCombinedPhase} {
		setSearchIndexes(b, f, phase)
		// История планов предыдущего кандидата не влияет на следующий.
		f.pool.Reset()
		bytes, err := searchIndexBytes(b.Context(), f)
		if err != nil {
			b.Fatal(err)
		}
		b.Logf("SEARCH_INDEX phase=%s bytes=%d", phase, bytes)
		for _, public := range []bool{false, true} {
			reader, scope := New(f.pool), searchAdminScope
			if public {
				reader, scope = reader.PublicReads(), searchPublicScope
			}
			for _, tc := range cursorCases(reader) {
				for _, needle := range searchNeedles() {
					modes := []string{searchLegacyMode, searchCursorMode}
					if needle == searchCommonNeedle || needle == searchRareNeedle || needle == "a" || needle == searchLongNeedle {
						modes = append(modes, searchAfterMode, searchLateMode)
					}
					for _, mode := range modes {
						key := scope + "/" + tc.name + "/" + mode + "/" + needle
						b.Run(phase+"/"+key, func(b *testing.B) {
							if b.N != 1 && b.N != 20 {
								b.Fatal("search comparison requires -benchtime=20x")
							}
							options := domain.ListOptions{
								Search:     needle,
								Limit:      20,
								CursorPage: mode != searchLegacyMode,
							}
							if mode == searchAfterMode || mode == searchLateMode {
								positionKey := scope + "/" + tc.name
								pair, ok := positions[positionKey]
								if !ok {
									ids, err := tc.load(b.Context(), domain.ListOptions{
										Limit: 100000,
									})
									if err != nil || len(ids) == 0 {
										b.Fatal("missing cursor scope rows", err)
									}
									for i, offset := range []int{min(20, len(ids)-1), (len(ids) - 1) * 95 / 100} {
										position, err := searchPosition(b.Context(), f, tc.name, ids[offset])
										if err != nil {
											b.Fatal(err)
										}
										pair[i] = position
									}
									positions[positionKey] = pair
								}
								options.After = &pair[0]
								if mode == searchLateMode {
									options.After = &pair[1]
								}
							}
							items, loadErr := tc.load(b.Context(), options)
							if loadErr != nil {
								b.Fatal(loadErr)
							}
							digest := sha256.Sum256([]byte(strings.Join(items, ",")))
							if phase == searchBaselinePhase {
								baseline[key] = digest
							} else if digest != baseline[key] {
								b.Fatal("index changed search rows or order", key)
							}
							statement := tc.statement(options)
							before := searchPreparedCounts(b, f, statement)
							samples := make([]time.Duration, b.N)
							b.ReportAllocs()
							b.ResetTimer()
							for i := range b.N {
								start := time.Now()
								if _, err := tc.load(b.Context(), options); err != nil {
									b.Fatal(err)
								}
								samples[i] = time.Since(start)
							}
							b.StopTimer()
							cursorSamples(b, samples)
							b.ReportMetric(float64(bytes), "index-bytes")
							after := searchPreparedCounts(b, f, statement)
							if after.Name != before.Name || after.Generic-before.Generic+after.Custom-before.Custom != int64(b.N) {
								b.Fatal("measured executions differ from prepared statement counters")
							}
							plan := searchExplainPrepared(b, f, statement, after)
							explained := searchPreparedCounts(b, f, statement)
							if explained.Name != after.Name || explained.Generic-after.Generic+explained.Custom-after.Custom != 1 {
								b.Fatal("EXPLAIN did not use the measured prepared statement")
							}
							record := struct {
								Phase      string
								Key        string
								Rows       int
								Plan       json.RawMessage
								Before     searchPlanCounts
								After      searchPlanCounts
								Explained  searchPlanCounts
								IndexBytes int64
							}{
								Phase:      phase,
								Key:        key,
								Rows:       len(items),
								Plan:       plan,
								Before:     before,
								After:      after,
								Explained:  explained,
								IndexBytes: bytes,
							}
							encoded, err := json.Marshal(record)
							if err != nil {
								b.Fatal(err)
							}
							b.Logf("SEARCH_PLAN %s", encoded)
						})
					}
				}
			}
		}
		benchmarkSearchWrites(b, f, phase)
	}
}

func benchmarkSearchWrites(b *testing.B, f *cursorFixture, phase string) {
	b.Helper()
	for _, kind := range []string{string(domain.CatalogUniversities), string(domain.CatalogPrograms), string(domain.CatalogCourses), string(domain.CatalogTopics)} {
		benchmarkSearchTableWrites(b, f, phase, kind)
	}
}

func benchmarkSearchTableWrites(b *testing.B, f *cursorFixture, phase, kind string) {
	b.Helper()
	column := searchNameColumn
	insert := `INSERT INTO universities(name,short_name,status,created_by,updated_by)
		SELECT $1||n,$1||n||' alias','draft',$2,$2 FROM generate_series(1,100) AS n`
	parent := ""
	switch kind {
	case string(domain.CatalogUniversities):
	case string(domain.CatalogPrograms):
		insert = `INSERT INTO programs(name,status,created_by,updated_by,university_id)
			SELECT $1||n,'draft',$2,$2,$3 FROM generate_series(1,100) AS n`
		parent = cursorUniversity
	case string(domain.CatalogCourses):
		insert = `INSERT INTO courses(name,slug,status,created_by,updated_by,program_id)
			SELECT $1||n,$1||n,'draft',$2,$2,$3 FROM generate_series(1,100) AS n`
		parent = cursorProgram
	case string(domain.CatalogTopics):
		column = searchTitleColumn
		insert = `INSERT INTO topics(title,slug,status,created_by,updated_by,course_id)
			SELECT $1||n,$1||n,'draft',$2,$2,$3 FROM generate_series(1,100) AS n`
		parent = cursorCourse
	default:
		b.Fatal("unknown search write fixture table")
	}
	for _, update := range []bool{false, true} {
		operation := "insert"
		if update {
			operation = "update"
		}
		b.Run(phase+"/write/"+kind+"/"+operation, func(b *testing.B) {
			if b.N != 1 && b.N != 20 {
				b.Fatal("write comparison requires -benchtime=20x")
			}
			samples := make([]time.Duration, b.N)
			var cleanupTotal, cleanupMax time.Duration
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				b.StopTimer()
				cleanupStarted := time.Now()
				searchWriteClean(b, f, kind)
				cleanup := time.Since(cleanupStarted)
				cleanupTotal += cleanup
				cleanupMax = max(cleanupMax, cleanup)
				label := "Write " + uuid.NewString()
				query := insert
				args := []any{label, cursorActor}
				if parent != "" {
					args = append(args, parent)
				}
				if update {
					// Имена ниже заданы самим fixture, не входом API.
					tableSQL, columnSQL := pgx.Identifier{kind}.Sanitize(), pgx.Identifier{column}.Sanitize()
					assignment := columnSQL + "=" + columnSQL + "||$1"
					if kind == string(domain.CatalogUniversities) {
						assignment += ",short_name=short_name||$1"
					}
					query = "UPDATE " + tableSQL + " SET " + assignment + " WHERE id IN (SELECT id FROM " + tableSQL +
						" WHERE " + columnSQL + " LIKE 'Catalog %' ORDER BY id DESC LIMIT 100)"
					args = args[:1]
				}
				transaction, err := f.pool.Begin(b.Context())
				if err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				start := time.Now()
				_, writeErr := transaction.Exec(b.Context(), query, args...)
				samples[i] = time.Since(start)
				b.StopTimer()
				rollbackErr := transaction.Rollback(b.Context())
				if writeErr != nil || rollbackErr != nil {
					b.Fatal(writeErr, rollbackErr)
				}
				b.StartTimer()
			}
			b.StopTimer()
			cursorSamples(b, samples)
			b.ReportMetric(float64(cleanupTotal.Microseconds())/1000/float64(b.N), "cleanup-ms/batch")
			b.ReportMetric(float64(cleanupMax.Microseconds())/1000, "max-cleanup-ms")
			b.Logf("SEARCH_WRITE phase=%s table=%s operation=%s batch=100 p50=%s p95=%s cleanup_mean=%s cleanup_max=%s", phase, kind, operation,
				samples[len(samples)/2], samples[(len(samples)-1)*95/100], cleanupTotal/time.Duration(b.N), cleanupMax)
		})
	}
}
