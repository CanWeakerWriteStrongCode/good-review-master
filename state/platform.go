package state

import (
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
)

// PlatformTenant 云 Harness 平台租户。
type PlatformTenant struct {
	ID        string
	Name      string
	Status    string
	CreatedAt int64
}

// PlatformApp 云 Harness 平台租户下的接入 App。
type PlatformApp struct {
	ID          string
	TenantID    string
	Name        string
	Description string
	Status      string
	CreatedAt   int64
}

// EnsurePlatformDefaults 幂等 seed 默认租户与默认 App。
// 已存在的记录不覆盖名称/描述/状态（避免每次重启覆盖人工修改）。
func (s *Store) EnsurePlatformDefaults(tenantID, appID string) error {
	tenantID = strings.TrimSpace(tenantID)
	appID = strings.TrimSpace(appID)
	if tenantID == "" || appID == "" {
		return errors.New("平台默认 tenantID/appID 不能为空")
	}
	now := time.Now().Unix()
	return s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`INSERT INTO tenants (id, name, status, created_at) VALUES (?, ?, 'active', ?)
			ON CONFLICT (id) DO NOTHING`, tenantID, tenantID, now).Error; err != nil {
			return err
		}
		return tx.Exec(`INSERT INTO apps (id, tenant_id, name, description, status, created_at)
			VALUES (?, ?, ?, '', 'active', ?) ON CONFLICT (tenant_id, id) DO NOTHING`, appID, tenantID, appID, now).Error
	})
}

// GetPlatformTenant 查询租户。
func (s *Store) GetPlatformTenant(id string) (PlatformTenant, bool, error) {
	var rows []struct {
		ID        string
		Name      string
		Status    string
		CreatedAt int64
	}
	err := s.db.Raw(`SELECT id, name, status, created_at FROM tenants WHERE id = ?`, id).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return PlatformTenant{}, false, err
	}
	r := rows[0]
	return PlatformTenant{ID: r.ID, Name: r.Name, Status: r.Status, CreatedAt: r.CreatedAt}, true, nil
}

// GetPlatformApp 查询某租户下的 App。
func (s *Store) GetPlatformApp(tenantID, appID string) (PlatformApp, bool, error) {
	var rows []struct {
		ID          string
		TenantID    string
		Name        string
		Description string
		Status      string
		CreatedAt   int64
	}
	err := s.db.Raw(`SELECT id, tenant_id, name, description, status, created_at FROM apps WHERE tenant_id = ? AND id = ?`,
		tenantID, appID).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return PlatformApp{}, false, err
	}
	r := rows[0]
	return PlatformApp{ID: r.ID, TenantID: r.TenantID, Name: r.Name, Description: r.Description, Status: r.Status, CreatedAt: r.CreatedAt}, true, nil
}
