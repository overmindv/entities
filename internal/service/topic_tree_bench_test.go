package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/overmindv/entities/internal/domain"
)

type treeBenchmarkStore struct {
	Store
	topics []domain.Topic
}

func (s treeBenchmarkStore) ListTopics(context.Context, string, domain.ListOptions) ([]domain.Topic, error) {
	return s.topics, nil
}

func (s treeBenchmarkStore) ListTopicTree(context.Context, string) ([]domain.Topic, error) {
	return s.topics, nil
}

func BenchmarkTopicTreeResponse(b *testing.B) {
	for _, count := range []int{1000, 10000} {
		b.Run(fmt.Sprintf("nodes=%d", count), func(b *testing.B) {
			topics := make([]domain.Topic, count)
			for i := range topics {
				topics[i] = domain.Topic{
					ID:          fmt.Sprintf("topic-%d", i),
					Title:       fmt.Sprintf("Topic %d", i),
					Description: strings.Repeat("x", 128),
					OrderIndex:  i,
					Status:      domain.StatusActive,
				}
			}
			catalog := New(treeBenchmarkStore{
				topics: topics,
			})
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				tree, err := catalog.TopicTree(b.Context(), "")
				if err != nil {
					b.Error(err)

					return
				}
				payload, err := json.Marshal(tree)
				if err != nil {
					b.Error(err)

					return
				}
				b.ReportMetric(float64(len(payload)), "response-B")
			}
		})
	}
}
