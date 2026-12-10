package repository

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	pg "github.com/go-jet/jet/v2/postgres"

	db "github.com/overmindv/entities/internal/adapter/postgres"
	"github.com/overmindv/entities/internal/domain"
)

func TestTopicCourseOffsetParameters(t *testing.T) {
	t.Parallel()
	search := "offset'); SELECT pg_sleep(10); --"
	query, args := publicCourseTopicPage(cursorCourse, domain.ListOptions{
		Limit:  20,
		Offset: math.MaxInt,
		Search: search,
	}).Sql()
	if strings.Contains(query, search) || strings.Contains(query, cursorCourse) {
		t.Fatal("request value became SQL")
	}
	found := false
	for _, arg := range args {
		if text, ok := arg.(string); ok && text == catalogSearchPattern(search) {
			found = true
		}
	}
	if !found {
		t.Fatal("search pattern is not bound")
	}
}

//nolint:paralleltest // Последовательно меняет видимость в собственной схеме.
func TestTopicCourseOffsetHTTPParity(t *testing.T) {
	f := newTopicOffsetFixture(t, 200, topicOffsetDataset{
		long:  10,
		dense: true,
		tree:  true,
		wide:  true,
	})
	topicTextExec(t, f, `INSERT INTO courses(id,name,slug,status,created_by,updated_by)
		VALUES ($1,'Other','other','active',$2,$2)`, cursorSparseCourse, cursorActor)
	topicTextExec(t, f, `INSERT INTO topics(id,course_id,title,slug,status,created_by,updated_by)
		VALUES ('45000000-0000-4000-8000-000000000001',$1,'Other root','other-root','active',$2,$2)`, cursorSparseCourse, cursorActor)
	topicTextExec(t, f, `UPDATE topics SET status='hidden' WHERE id='44000000-0000-4000-8000-000000000003'`)
	topicTextExec(t, f, `UPDATE topics SET status='draft' WHERE id='44000000-0000-4000-8000-000000000004'`)
	topicTextExec(t, f, `UPDATE topics SET deleted_at=now() WHERE id='44000000-0000-4000-8000-000000000005'`)
	topicTextExec(t, f, `UPDATE topics SET parent_topic_id='44000000-0000-4000-8000-000000000060'
		WHERE id='44000000-0000-4000-8000-000000000006'`)
	topicTextExec(t, f, `UPDATE topics SET parent_topic_id='45000000-0000-4000-8000-000000000001'
		WHERE id='44000000-0000-4000-8000-000000000007'`)
	topicTextExec(t, f, `UPDATE topics SET title='Ancestor without matching text'
		WHERE id='44000000-0000-4000-8000-000000000010'`)
	topicTextExec(t, f, `UPDATE topics SET title='50%_path\name'
		WHERE id='44000000-0000-4000-8000-000000000001'`)
	handler := topicHandler(t, New(f.pool))
	for _, role := range []string{"", "admin"} {
		for _, options := range []domain.ListOptions{
			{
				Search: "",
			},
			{
				Search: "Topic 000050",
			},
			{
				Search: `%_path\name`,
			},
			{
				Search: "'; SELECT pg_sleep(10); --",
			},
			{
				Status: "active",
			},
			{
				Status: "hidden",
			},
			{
				Status: "draft",
			},
		} {
			for _, parent := range []string{cursorCourse, cursorSparseCourse} {
				assertTopicOffsetHTTP(t, f, handler, role, parent, options)
			}
		}
	}
	// Смена видимости должна учитываться следующим запросом, без кеша обхода.
	for _, query := range []string{
		"UPDATE topics SET status='active' WHERE id='44000000-0000-4000-8000-000000000003'",
		"UPDATE topics SET status='hidden' WHERE id='44000000-0000-4000-8000-000000000001'",
		"UPDATE topics SET status='active' WHERE id='44000000-0000-4000-8000-000000000001'",
		"UPDATE universities SET status='hidden'",
		"UPDATE universities SET status='active'",
		"UPDATE programs SET deleted_at=now()",
		"UPDATE programs SET deleted_at=NULL",
		"UPDATE courses SET deleted_at=now() WHERE id='33000000-0000-4000-8000-000000000001'",
	} {
		topicTextExec(t, f, query)
		assertTopicOffsetHTTP(t, f, handler, "", cursorCourse, domain.ListOptions{})
	}
}

//nolint:paralleltest // Проверяет линейную иерархию в отдельной схеме PostgreSQL.
func TestTopicCourseOffsetDeepChain(t *testing.T) {
	const count = 10000
	f := newTopicOffsetFixture(t, count, topicOffsetDataset{})
	topicTextExec(t, f, `UPDATE topics t SET parent_topic_id=
		('44000000-0000-4000-8000-'||lpad((n-1)::text,12,'0'))::uuid
		FROM generate_series(2,$1)n
		WHERE t.id=('44000000-0000-4000-8000-'||lpad(n::text,12,'0'))::uuid`, count)
	topicTextExec(t, f, "VACUUM (ANALYZE) topics")
	options := domain.ListOptions{
		Limit:  20,
		Offset: count - 50,
	}
	before := topicTextLoad(t, f, topicOffsetCourseReference(cursorCourse, options))
	after := topicTextLoad(t, f, publicCourseTopicPage(cursorCourse, options))
	if len(after) != 20 || !reflect.DeepEqual(before, after) {
		t.Fatal("deep chain changed visible page")
	}
	statement := publicCourseTopicPage(cursorCourse, options)
	beforeCounts := searchPreparedCounts(t, f, statement)
	for range 12 {
		if !reflect.DeepEqual(after, topicTextLoad(t, f, statement)) {
			t.Fatal("prepared chain plan changed visible IDs")
		}
	}
	afterCounts := searchPreparedCounts(t, f, statement)
	if afterCounts.Name != beforeCounts.Name || afterCounts.Custom-beforeCounts.Custom+afterCounts.Generic-beforeCounts.Generic != 12 {
		t.Fatal("chain statement count differs from warmup")
	}
	plan := searchExplainPrepared(t, f, statement, afterCounts)
	explained := searchPreparedCounts(t, f, statement)
	if explained.Name != afterCounts.Name || explained.Custom-afterCounts.Custom+explained.Generic-afterCounts.Generic != 1 {
		t.Fatal("chain EXPLAIN did not use measured statement")
	}
	var parsed []struct {
		Plan cursorPlan
	}
	if err := json.Unmarshal(plan, &parsed); err != nil || len(parsed) != 1 {
		t.Fatal("invalid chain plan", err)
	}
	work := topicOffsetScanWork(parsed[0].Plan)
	if work > count*20 {
		t.Fatal("deep chain repeatedly scans the full parent set", work)
	}
	record, err := json.Marshal(struct {
		Depth     int
		ScanRows  float64
		Plan      json.RawMessage
		Before    searchPlanCounts
		After     searchPlanCounts
		Explained searchPlanCounts
	}{
		Depth:     count,
		ScanRows:  work,
		Plan:      plan,
		Before:    beforeCounts,
		After:     afterCounts,
		Explained: explained,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("CHAIN_PLAN %s", record)
	topicTextExec(t, f, `UPDATE topics SET status='hidden' WHERE id='44000000-0000-4000-8000-000000005000'`)
	items, err := New(f.pool).PublicReads().ListTopics(t.Context(), cursorCourse, options)
	if err != nil || len(items) != 0 {
		t.Fatal("deep hidden ancestor leaked", err)
	}
}

func topicOffsetScanWork(plan cursorPlan) float64 {
	var work float64
	if strings.Contains(plan.Node, "Scan") {
		work = (plan.Rows + plan.Filtered) * plan.Loops
	}
	for _, child := range plan.Plans {
		work += topicOffsetScanWork(child)
	}

	return work
}

func assertTopicOffsetHTTP(t *testing.T, f *cursorFixture, handler http.Handler, role, parent string, options domain.ListOptions) {
	t.Helper()
	table := topics
	var read pg.Table = topics
	if role == "" {
		read = publicTopics
	}
	statement := read.SELECT(topicColumns(table)).
		WHERE(catalogFilter(table.DeletedAt, table.Status, table.Title, options).AND(table.CourseID.EQ(db.UUID(parent)))).
		ORDER_BY(table.OrderIndex.ASC(), table.Title.ASC(), table.ID.ASC())
	rows, err := db.Query(t.Context(), f.pool, statement)
	if err != nil {
		t.Fatal(err)
	}
	expected := make([]domain.Topic, 0)
	for rows.Next() {
		item, scanErr := scanTopic(rows)
		if scanErr != nil {
			rows.Close()
			t.Fatal(scanErr)
		}
		expected = append(expected, item)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	query := url.Values{"course_id": {parent}, "limit": {"7"}, "search": {options.Search}, "status": {options.Status}}
	actual := make([]domain.Topic, 0)
	for offset := 0; ; offset += 7 {
		if offset > 210 {
			t.Fatal("offset traversal did not terminate")
		}
		query.Set("offset", fmt.Sprint(offset))
		body := topicRequest(t, handler, cursorActor, role, http.MethodGet, "/v1/topics?"+query.Encode(), nil, http.StatusOK)
		var page []domain.Topic
		if err = json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		actual = append(actual, page...)
		if len(page) < 7 {
			break
		}
	}
	wantJSON, err := json.Marshal(expected)
	if err != nil {
		t.Fatal(err)
	}
	gotJSON, err := json.Marshal(actual)
	if err != nil || string(wantJSON) != string(gotJSON) {
		t.Fatal("offset changed full topic payload or order", role, parent, options, err)
	}
	query.Del("offset")
	query.Set("cursor", "")
	var keyset []json.RawMessage
	for pages := 0; ; pages++ {
		if pages > 30 {
			t.Fatal("cursor traversal did not terminate")
		}
		body := topicRequest(t, handler, cursorActor, role, http.MethodGet, "/v1/topics?"+query.Encode(), nil, http.StatusOK)
		var page cursorPageBody
		if err = json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		keyset = append(keyset, page.Items...)
		if page.Next == "" {
			break
		}
		query.Set("cursor", page.Next)
	}
	var want []json.RawMessage
	if err = json.Unmarshal(wantJSON, &want); err != nil || len(want) != len(keyset) {
		t.Fatal("cursor count differs from offset", err)
	}
	for i := range want {
		var expectedItem, actualItem domain.Topic
		if err = json.Unmarshal(want[i], &expectedItem); err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(keyset[i], &actualItem); err != nil || !reflect.DeepEqual(expectedItem, actualItem) {
			t.Fatal("cursor payload differs from offset", err)
		}
	}
}
