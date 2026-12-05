package domain

// Бюджет полного дерева согласован с лимитом ответа клиента api-gateway.
const (
	MaxTopicTreeNodes = 10000
	MaxTopicTreeDepth = 64
	MaxTopicTreeBytes = 8 << 20
)
