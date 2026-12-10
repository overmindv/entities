package service

import (
	"encoding/json"
	"net/http"
	"sort"

	"github.com/overmindv/entities/internal/apperror"
	"github.com/overmindv/entities/internal/domain"
)

// BuildTopicTree проверяет бюджет и иерархию до связывания узлов, без рекурсии.
func BuildTopicTree(topics []domain.Topic) ([]*domain.TopicTreeNode, error) {
	if len(topics) > domain.MaxTopicTreeNodes {
		return nil, topicTreeLimit()
	}
	positions := make(map[string]int, len(topics))
	groups := make(map[string]bool, len(topics))
	// Внешние скобки и завершающий перевод строки json.Encoder.
	size := topicTreeSize{
		bytes: 3,
	}
	encoder := json.NewEncoder(&size)
	for i := range topics {
		topic := &topics[i]
		if _, duplicate := positions[topic.ID]; duplicate || topic.ID == "" {
			return nil, invalidTopicTree()
		}
		positions[topic.ID] = i
		if err := encoder.Encode(topic); err != nil {
			return nil, err
		}
		size.bytes += len(`{"topic":,"children":[]}`) - 1
		parent := ""
		if topic.ParentTopicID != nil {
			parent = *topic.ParentTopicID
		}
		if groups[parent] {
			size.bytes++
		}
		groups[parent] = true
		if size.bytes > domain.MaxTopicTreeBytes {
			return nil, topicTreeLimit()
		}
	}
	parents := make([]int, len(topics))
	for i, topic := range topics {
		parents[i] = -1
		if topic.ParentTopicID == nil {
			continue
		}
		parent, found := positions[*topic.ParentTopicID]
		if !found || !sameOptionalString(topic.CourseID, topics[parent].CourseID) {
			return nil, invalidTopicTree()
		}
		parents[i] = parent
	}
	depths := make([]int, len(topics))
	visiting := make([]bool, len(topics))
	path := make([]int, 0, domain.MaxTopicTreeDepth)
	for i := range topics {
		path = path[:0]
		current := i
		for current >= 0 && depths[current] == 0 {
			if visiting[current] {
				return nil, invalidTopicTree()
			}
			visiting[current] = true
			path = append(path, current)
			current = parents[current]
		}
		depth := 0
		if current >= 0 {
			depth = depths[current]
		}
		if depth+len(path) > domain.MaxTopicTreeDepth {
			return nil, topicTreeLimit()
		}
		for j := len(path) - 1; j >= 0; j-- {
			depth++
			depths[path[j]] = depth
			visiting[path[j]] = false
		}
	}
	nodes := make([]*domain.TopicTreeNode, len(topics))
	for i, topic := range topics {
		nodes[i] = &domain.TopicTreeNode{
			Topic:    topic,
			Children: make([]*domain.TopicTreeNode, 0),
		}
	}
	roots := make([]*domain.TopicTreeNode, 0)
	for i, parent := range parents {
		if parent < 0 {
			roots = append(roots, nodes[i])
		} else {
			nodes[parent].Children = append(nodes[parent].Children, nodes[i])
		}
	}
	sortTopicNodes(roots)
	for _, node := range nodes {
		sortTopicNodes(node.Children)
	}

	return roots, nil
}

// Encoder повторно использует буфер, а подсчет не сохраняет копии JSON каждой темы.
type topicTreeSize struct {
	bytes int
}

func (s *topicTreeSize) Write(payload []byte) (int, error) {
	s.bytes += len(payload)

	return len(payload), nil
}

func sortTopicNodes(nodes []*domain.TopicTreeNode) {
	if len(nodes) > 1 {
		sort.SliceStable(nodes, func(i, j int) bool { return nodes[i].Topic.OrderIndex < nodes[j].Topic.OrderIndex })
	}
}

func topicTreeLimit() error {
	return apperror.New(apperror.TopicTreeLimitExceeded, "дерево тем превышает лимит; используйте список с пагинацией", http.StatusUnprocessableEntity)
}

func invalidTopicTree() error {
	return apperror.New(apperror.InvalidTopicTree, "иерархия тем некорректна", http.StatusConflict)
}
