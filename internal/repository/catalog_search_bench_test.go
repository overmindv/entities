package repository

import (
	"strings"
	"testing"
)

func BenchmarkCatalogSearchSQL(b *testing.B) {
	for _, fixture := range []struct {
		name   string
		search string
	}{
		{
			name:   "plain",
			search: "Algorithms",
		},
		{
			name:   "unicode",
			search: "Алгоритмы и графы",
		},
		{
			name:   "metacharacters",
			search: `100%_path\name`,
		},
		{
			name:   "max_plain",
			search: strings.Repeat("a", 1024),
		},
		{
			name:   "max_metacharacters",
			search: strings.Repeat(`_%\`, 341) + "_",
		},
	} {
		b.Run(fixture.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				sql, args := universities.SELECT(universities.ID).WHERE(catalogSearch(universities.Name, fixture.search)).Sql()
				if len(sql) == 0 || len(args) != 1 {
					b.Fatal("invalid parameterized search")
				}
			}
		})
	}
}
