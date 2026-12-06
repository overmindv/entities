package service

import (
	"strings"
	"testing"
)

func TestTopicSlug(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "   ", "Explicit SLUG", strings.Repeat("x", 4096)} {
		if got := topicSlug(value, "Short topic"); got != Slug(value, "Short topic") {
			t.Error("short title or explicit slug changed")
		}
	}
	for _, size := range []int{1023, 1024, 1025} {
		value := strings.Repeat("a", size)
		got := topicSlug("", value)
		if len(got) > maxGeneratedTopicSlugBytes || (size <= maxGeneratedTopicSlugBytes && got != value) {
			t.Error("slug changed below the boundary or exceeded it", size)
		}
	}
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
