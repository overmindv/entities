package service

import (
	"strings"
	"testing"
)

func TestTopicSlug(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		value     string
		title     string
		truncated bool
	}{
		{
			name:  "short title",
			title: "Short topic",
		},
		{
			name:  "whitespace uses title",
			value: "   ",
			title: "Short topic",
		},
		{
			name:  "explicit slug",
			value: "Explicit SLUG",
			title: "Short topic",
		},
		{
			name:  "long explicit slug is preserved",
			value: strings.Repeat("x", 4096),
			title: "Short topic",
		},
		{
			name:  "generated slug below limit",
			title: strings.Repeat("a", maxGeneratedTopicSlugBytes-1),
		},
		{
			name:  "generated slug at limit",
			title: strings.Repeat("a", maxGeneratedTopicSlugBytes),
		},
		{
			name:      "generated slug above limit",
			title:     strings.Repeat("a", maxGeneratedTopicSlugBytes+1),
			truncated: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := topicSlug(test.value, test.title)
			if test.truncated {
				if len(got) > maxGeneratedTopicSlugBytes {
					t.Errorf("generated slug length = %d, want at most %d", len(got), maxGeneratedTopicSlugBytes)
				}
			} else if want := Slug(test.value, test.title); got != want {
				t.Error("slug differs from the regular catalog slug")
			}
		})
	}
	// Длинные заголовки с общим началом должны давать разные адреса.
	title := strings.Repeat("Long topic ", 500)
	first := topicSlug("", title)
	if len(first) > maxGeneratedTopicSlugBytes || first == "" || first != topicSlug(" ", title) {
		t.Error("generated slug is not bounded and deterministic")
	}
	if first == topicSlug("", title+"tail") {
		t.Error("truncated tails must remain distinct")
	}
	if len(Slug("", title)) <= maxGeneratedTopicSlugBytes {
		t.Error("other catalog slug generation changed")
	}
	for _, char := range first {
		if char != '-' && (char < 'a' || char > 'z') && (char < '0' || char > '9') {
			t.Error("generated slug contains a non-ASCII slug character")
		}
	}
}
