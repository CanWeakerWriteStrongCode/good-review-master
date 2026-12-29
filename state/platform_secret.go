package state

import "context"

// ListAllPlatformKnowledgeSourceSecrets 读取全部租户的知识源加密密文（仅供密钥轮换任务使用）。
func (s *Store) ListAllPlatformKnowledgeSourceSecrets(ctx context.Context) ([]PlatformKnowledgeSource, error) {
	rows := make([]PlatformKnowledgeSource, 0)
	err := s.db.WithContext(ctx).Raw(`SELECT source_id, tenant_id, app_id, type, name, config_encrypted, status, created_at, updated_at FROM platform_knowledge_sources ORDER BY created_at ASC`).Scan(&rows).Error
	return rows, err
}

// UpdatePlatformKnowledgeSourceSecret 仅更新知识源密文列（不影响状态与时间戳）。
func (s *Store) UpdatePlatformKnowledgeSourceSecret(ctx context.Context, id, encrypted string) error {
	return s.db.WithContext(ctx).Exec(`UPDATE platform_knowledge_sources SET config_encrypted = ? WHERE source_id = ?`, encrypted, id).Error
}

// ListAllPlatformWebhookSecrets 读取全部 Webhook 的 secret 密文（仅供密钥轮换任务使用）。
func (s *Store) ListAllPlatformWebhookSecrets(ctx context.Context) ([]PlatformWebhook, error) {
	rows := make([]PlatformWebhook, 0)
	err := s.db.WithContext(ctx).Raw(`SELECT ` + platformWebhookCols + ` FROM platform_webhooks ORDER BY created_at ASC`).Scan(&rows).Error
	return rows, err
}

// UpdatePlatformWebhookSecret 仅更新 Webhook secret 密文列。
func (s *Store) UpdatePlatformWebhookSecret(ctx context.Context, id, encrypted string) error {
	return s.db.WithContext(ctx).Exec(`UPDATE platform_webhooks SET secret_encrypted = ? WHERE webhook_id = ?`, encrypted, id).Error
}
