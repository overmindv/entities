package repository

import (
	"crypto/rand"
	"encoding/base64"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

const topicTextVersion int64 = 202612060001

func newTopicTextFixture(tb testing.TB) *cursorFixture {
	tb.Helper()
	f := newCursorFixture(tb, false)
	db := stdlib.OpenDB(*f.pool.Config().ConnConfig)
	defer func() { _ = db.Close() }()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS("../../migrations"),
		goose.WithAllowOutofOrder(true), goose.WithExcludeVersions([]int64{202609040001}))
	if err != nil {
		tb.Fatal(err)
	}
	if _, err = provider.UpTo(tb.Context(), 202612050001); err != nil {
		tb.Fatal(err)
	}

	return f
}

func topicWideTitle(tb testing.TB) string {
	tb.Helper()
	data := make([]byte, 3072)
	if _, err := rand.Read(data); err != nil {
		tb.Fatal(err)
	}

	return "Long topic " + base64.RawURLEncoding.EncodeToString(data)
}

type topicWriteState struct {
	Rows     int64
	Events   int64
	Versions int64
	Revision int64
	Graphs   int64
	Data     string
}

func topicCommittedState(tb testing.TB, f *cursorFixture) topicWriteState {
	tb.Helper()
	var state topicWriteState
	if err := f.pool.QueryRow(tb.Context(), `SELECT (SELECT count(*) FROM topics),
		(SELECT count(*) FROM outbox_events), (SELECT coalesce(sum(version),0) FROM catalog_aggregate_versions),
		(SELECT revision FROM catalog_clock WHERE singleton), (SELECT count(*) FROM catalog_graph_versions),
		(SELECT coalesce(jsonb_agg(to_jsonb(t) ORDER BY id),'[]')::text FROM topics t)`).
		Scan(&state.Rows, &state.Events, &state.Versions, &state.Revision, &state.Graphs, &state.Data); err != nil {
		tb.Fatal(err)
	}

	return state
}

func seedTopicText(tb testing.TB, f *cursorFixture, count int, mixed bool) {
	tb.Helper()
	topicTextExec(tb, f, `INSERT INTO universities(id,name,status,created_by,updated_by)
		VALUES ($1,'University','active',$2,$2)`, cursorUniversity, cursorActor)
	topicTextExec(tb, f, `INSERT INTO programs(id,university_id,name,status,created_by,updated_by)
		VALUES ($1,$2,'Program','active',$3,$3)`, cursorProgram, cursorUniversity, cursorActor)
	topicTextExec(tb, f, `INSERT INTO courses(id,program_id,name,slug,status,created_by,updated_by)
		VALUES ($1,$2,'Course','course','active',$3,$3)`, cursorCourse, cursorProgram, cursorActor)
	topicTextExec(tb, f, `INSERT INTO topics(id,course_id,title,slug,order_index,status,created_by,updated_by)
		SELECT ('44000000-0000-4000-8000-'||lpad(n::text,12,'0'))::uuid,$2,
			'Topic '||lpad((n/2)::text,6,'0')||CASE WHEN $4 AND n%10=0 THEN repeat(' long',800) ELSE '' END,
			'topic-'||n,n/1000,'active',$3,$3 FROM generate_series(1,$1) AS n`, count, cursorCourse, cursorActor, mixed)
	topicTextExec(tb, f, "VACUUM (ANALYZE) topics")
}
