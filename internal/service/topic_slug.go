package service

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const maxGeneratedTopicSlugBytes = 1024

func topicSlug(value, title string) string {
	slug := Slug(value, title)
	if strings.TrimSpace(value) != "" || len(slug) <= maxGeneratedTopicSlugBytes {
		return slug
	}
	digest := sha256.Sum256([]byte(slug))
	suffix := hex.EncodeToString(digest[:])
	prefix := strings.TrimRight(slug[:maxGeneratedTopicSlugBytes-len(suffix)-1], "-")

	return prefix + "-" + suffix
}
