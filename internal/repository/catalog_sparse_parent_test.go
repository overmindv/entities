package repository

import (
	"strings"
	"testing"
)

func cursorPlanHasParentBoundary(plan cursorPlan, tc sparseCursorCase) bool {
	if plan.Index != "" && plan.Loops > 0 && strings.Contains(plan.Condition, tc.parentColumn+" = ") {
		for _, prefix := range []string{"", tc.table + ".", tc.table + "_1."} {
			keys := make([]string, len(tc.keys))
			for i, key := range tc.keys {
				keys[i] = prefix + key
			}
			boundary := "ROW(" + strings.Join(keys, ", ") + ") "
			if strings.Contains(plan.Condition, boundary+"> ROW(") || strings.Contains(plan.Condition, boundary+">= ROW(") {
				return true
			}
		}
	}
	for _, child := range plan.Plans {
		if cursorPlanHasParentBoundary(child, tc) {
			return true
		}
	}

	return false
}

func TestCursorParentBoundary(t *testing.T) {
	t.Parallel()
	tc := sparseCursorCases(New(nil))[0]
	full := cursorPlan{
		Index:     "another_index_name",
		Condition: "((university_id = $1) AND (ROW(name, id) > ROW($2, $3)))",
		Rows:      21,
		Loops:     1,
	}
	for _, item := range []struct {
		name string
		plan cursorPlan
		want bool
	}{
		{
			name: "full",
			plan: full,
			want: true,
		},
		{
			name: "inclusive_seek",
			plan: cursorPlan{
				Index:     full.Index,
				Condition: "((university_id = $1) AND (ROW(name, id) >= ROW($2, $3)))",
				Loops:     1,
			},
			want: true,
		},
		{
			name: "inclusive_missing_id",
			plan: cursorPlan{
				Index:     full.Index,
				Condition: "((university_id = $1) AND (ROW(name) >= ROW($2)))",
				Loops:     1,
			},
		},
		{
			name: "inclusive_wrong_order",
			plan: cursorPlan{
				Index:     full.Index,
				Condition: "((university_id = $1) AND (ROW(id, name) >= ROW($2, $3)))",
				Loops:     1,
			},
		},
		{
			name: "nested",
			plan: cursorPlan{
				Plans: []cursorPlan{full},
			},
			want: true,
		},
		{
			name: "parent_only_as_filter",
			plan: cursorPlan{
				Index:     "programs_parent_cursor_idx",
				Condition: "(ROW(name, id) > ROW($1, $2))",
				Loops:     1,
			},
		},
		{
			name: "missing_id",
			plan: cursorPlan{
				Index:     full.Index,
				Condition: "((university_id = $1) AND (ROW(name) > ROW($2)))",
				Loops:     1,
			},
		},
		{
			name: "wrong_order",
			plan: cursorPlan{
				Index:     full.Index,
				Condition: "((university_id = $1) AND (ROW(id, name) > ROW($2, $3)))",
				Loops:     1,
			},
		},
		{
			name: "not_executed",
			plan: cursorPlan{
				Index:     full.Index,
				Condition: full.Condition,
			},
		},
		{
			name: "different_nodes",
			plan: cursorPlan{
				Index:     full.Index,
				Condition: "(university_id = $1)",
				Loops:     1,
				Plans: []cursorPlan{
					{
						Index:     full.Index,
						Condition: "(ROW(name, id) > ROW($2, $3))",
						Loops:     1,
					},
				},
			},
		},
		{
			name: "qualified",
			plan: cursorPlan{
				Index:     full.Index,
				Condition: "((programs.university_id = $1) AND (ROW(programs.name, programs.id) > ROW($2, $3)))",
				Loops:     1,
			},
			want: true,
		},
	} {
		t.Run(item.name, func(t *testing.T) {
			t.Parallel()
			if got := cursorPlanHasParentBoundary(item.plan, tc); got != item.want {
				t.Error("incorrect composite boundary result", got, item.want)
			}
		})
	}
	topic := sparseCursorCases(New(nil))[2]
	plan := cursorPlan{
		Index:     "renamed_topic_index",
		Condition: "((course_id = $1) AND (ROW(order_index, title, id) > ROW($2, $3, $4)))",
		Loops:     1,
	}
	if !cursorPlanHasParentBoundary(plan, topic) || cursorPlanHasParentBoundary(plan, tc) {
		t.Error("topic boundary lost its own full key or parent scope")
	}
}

func TestSparseCursorScanRows(t *testing.T) {
	t.Parallel()
	plan := cursorPlan{
		Node:  "Limit",
		Rows:  21,
		Loops: 1,
		Plans: []cursorPlan{
			{
				Index:    "global",
				Rows:     21,
				Filtered: 20979,
				Loops:    1,
			},
			{
				Index: "never_executed",
				Rows:  100,
				Loops: 0,
			},
			{
				Node:     "Seq Scan",
				Rows:     3,
				Filtered: 7,
				Loops:    2,
			},
		},
	}
	if rows := sparseCursorScanRows(plan); rows != 21020 {
		t.Error("scan budget ignored filtered rows/loops or counted a parent node twice", rows)
	}
}
