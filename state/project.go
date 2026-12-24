package state

// projects / project_groups：公司级项目档案，以及「机器人 × 群 → 项目」映射。

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

const (
	ProjectStatusActive   = "active"
	ProjectStatusArchived = "archived"
)

// 项目与群映射的哨兵错误：管理端据它映射成业务错误码或允许继续。
var (
	ErrProjectNotFound    = errors.New("项目不存在")
	ErrProjectArchived    = errors.New("项目已归档")
	ErrGroupMappedByPeer  = errors.New("同一平台同一群已有其他机器人账号映射")
	ErrProjectGroupAbsent = errors.New("群映射不存在")
)

// Project 一个公司级业务项目。Knowledge / Publish / Extra 是 JSON 文本。
type Project struct {
	ID          int64  `gorm:"column:id;primaryKey;autoIncrement" json:"-"`
	ProjectID   string `gorm:"column:project_id" json:"project_id"`
	Name        string `gorm:"column:name" json:"name"`
	Description string `gorm:"column:description" json:"description"`
	Status      string `gorm:"column:status" json:"status"`
	Knowledge   string `gorm:"column:knowledge" json:"knowledge"`
	Publish     string `gorm:"column:publish" json:"publish"`
	Extra       string `gorm:"column:extra" json:"extra"`
	CreatedAt   int64  `gorm:"column:created_at" json:"created_at"`
	UpdatedAt   int64  `gorm:"column:updated_at" json:"updated_at"`
}

func (Project) TableName() string { return "projects" }

// ProjectKnowledgeConfig 是 projects.knowledge 的结构。
// RepoURL 独立于 Type：一个项目可以同时配置云对象存储文档（object_storage）和代码仓库。
// Path 仅为兼容旧 JSON 反序列化保留，新的 object_storage 不再使用本地目录路径。
type ProjectKnowledgeConfig struct {
	Type           string                 `json:"type,omitempty"`
	Path           string                 `json:"path,omitempty"`
	BaseURL        string                 `json:"base_url,omitempty"`
	CredentialRef  string                 `json:"credential_ref,omitempty"`
	Storage        *ProjectObjectStorage  `json:"storage,omitempty"`
	RepoURL        string                 `json:"repo_url,omitempty"`
	RepoRef        string                 `json:"repo_ref,omitempty"`
	RepoPath       string                 `json:"repo_path,omitempty"`
	RepoCredential *ProjectRepoCredential `json:"repo_credential,omitempty"`
	// RepoProtectedBranches 代理推送时禁止直接更新的分支（如 main/master）；空 = 仅禁删除与非分支 ref。
	RepoProtectedBranches []string `json:"repo_protected_branches,omitempty"`
}

// ProjectRepoCredential 是单个项目自己的代码仓库鉴权凭据，随 projects.knowledge 一起保存。
// Token / PrivateKey 落库前经 secretbox 加密；管理端接口只返回脱敏状态，不回传明文。
type ProjectRepoCredential struct {
	Type       string `json:"type,omitempty"`        // token（HTTPS Token/密码）| ssh_key（SSH 私钥）
	Username   string `json:"username,omitempty"`    // token 模式的用户名，缺省 oauth2
	Token      string `json:"token,omitempty"`       // HTTPS Token / 密码
	PrivateKey string `json:"private_key,omitempty"` // SSH 私钥（PEM / OpenSSH 格式，不支持带口令的私钥）
}

// ProjectPublishConfig 是 projects.publish 的结构。
type ProjectPublishConfig struct {
	Provider        string `json:"provider,omitempty"`
	FolderToken     string `json:"folder_token,omitempty"`
	PermissionScope string `json:"permission_scope,omitempty"`
}

// ProjectGroup 群映射与派活管理员名单。
type ProjectGroup struct {
	ID             int64  `gorm:"column:id;primaryKey;autoIncrement" json:"-"`
	ProjectID      string `gorm:"column:project_id" json:"project_id"`
	WorkspaceID    string `gorm:"column:workspace_id" json:"workspace_id"`
	GroupID        string `gorm:"column:group_id" json:"group_id"`
	DispatchAdmins string `gorm:"column:dispatch_admins" json:"dispatch_admins"`
	CreatedAt      int64  `gorm:"column:created_at" json:"created_at"`
	UpdatedAt      int64  `gorm:"column:updated_at" json:"updated_at"`
}

func (ProjectGroup) TableName() string { return "project_groups" }

// DispatchAdminsList 解码 JSON 数组名单。
func (g ProjectGroup) DispatchAdminsList() []string {
	return decodeStringList(g.DispatchAdmins)
}

func decodeStringList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

func encodeStringList(items []string) string {
	if items == nil {
		items = []string{}
	}
	payload, err := json.Marshal(items)
	if err != nil {
		return "[]"
	}
	return string(payload)
}

// KnowledgeConfig 解码知识来源配置。
func (p Project) KnowledgeConfig() ProjectKnowledgeConfig {
	var cfg ProjectKnowledgeConfig
	_ = json.Unmarshal([]byte(p.Knowledge), &cfg)
	return cfg
}

// PublishConfig 解码云文档发布配置。
func (p Project) PublishConfig() ProjectPublishConfig {
	var cfg ProjectPublishConfig
	_ = json.Unmarshal([]byte(p.Publish), &cfg)
	return cfg
}

// SaveProject 新建或更新项目（按 project_id upsert）。
func (s *Store) SaveProject(p Project) (Project, error) {
	if s == nil || p.ProjectID == "" {
		return Project{}, errors.New("project_id 不能为空")
	}
	if p.Name == "" {
		p.Name = p.ProjectID
	}
	if p.Status == "" {
		p.Status = ProjectStatusActive
	}
	if p.Knowledge == "" {
		p.Knowledge = "{}"
	}
	if p.Publish == "" {
		p.Publish = "{}"
	}
	if p.Extra == "" {
		p.Extra = "{}"
	}
	now := time.Now().Unix()
	res := s.db.Model(&Project{}).Where("project_id = ?", p.ProjectID).
		Updates(map[string]any{
			"name": p.Name, "description": p.Description, "status": p.Status,
			"knowledge": p.Knowledge, "publish": p.Publish, "extra": p.Extra,
			"updated_at": now,
		})
	if res.Error != nil {
		return Project{}, res.Error
	}
	if res.RowsAffected == 0 {
		p.CreatedAt = now
		p.UpdatedAt = now
		if err := s.db.Create(&p).Error; err != nil {
			return Project{}, err
		}
	}
	got, _, err := s.GetProject(p.ProjectID)
	return got, err
}

// EnsureProject 按业务键确保项目存在；已存在时不覆盖已有配置。
func (s *Store) EnsureProject(projectID, name string) (Project, error) {
	if got, ok, err := s.GetProject(projectID); err != nil {
		return Project{}, err
	} else if ok {
		if name != "" && got.Name != name {
			got.Name = name
			return s.SaveProject(got)
		}
		return got, nil
	}
	return s.SaveProject(Project{ProjectID: projectID, Name: name})
}

// GetProject 按 project_id 读项目。
func (s *Store) GetProject(projectID string) (Project, bool, error) {
	if s == nil || s.closed.Load() || projectID == "" {
		return Project{}, false, nil
	}
	var p Project
	err := s.db.Where("project_id = ?", projectID).First(&p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Project{}, false, nil
	}
	if err != nil {
		s.noteFailure("读取项目", err)
		return Project{}, false, err
	}
	return p, true, nil
}

// ListProjects 列出全部项目（按创建时间/ID 升序）。includeArchived=false 只返回 active。
func (s *Store) ListProjects(includeArchived bool) ([]Project, error) {
	if s == nil || s.closed.Load() {
		return []Project{}, nil
	}
	q := s.db.Model(&Project{}).Order("id ASC")
	if !includeArchived {
		q = q.Where("status = ?", ProjectStatusActive)
	}
	var rows []Project
	if err := q.Find(&rows).Error; err != nil {
		s.noteFailure("列出项目", err)
		return nil, err
	}
	return rows, nil
}

// ArchiveProject 归档项目。
func (s *Store) ArchiveProject(projectID string) error {
	if s == nil || projectID == "" {
		return errors.New("project_id 不能为空")
	}
	res := s.db.Model(&Project{}).Where("project_id = ?", projectID).
		Updates(map[string]any{"status": ProjectStatusArchived, "updated_at": time.Now().Unix()})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("%w：%s", ErrProjectNotFound, projectID)
	}
	return nil
}

// DeleteProject 删除项目及其群映射（管理端删除入口）。
func (s *Store) DeleteProject(projectID string) error {
	if s == nil || projectID == "" {
		return errors.New("project_id 不能为空")
	}
	return s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("project_id = ?", projectID).Delete(&Project{}).Error; err != nil {
			return err
		}
		return tx.Where("project_id = ?", projectID).Delete(&ProjectGroup{}).Error
	})
}

// MapGroup 把 (workspace_id, group_id) 映射到项目。
//
// 同一物理群（同平台 + 同 group_id）只允许一个机器人账号映射为 super agent；
// 否则同一个群会被两个账号重复派活。重复映射同一 (workspace, group) 时更新项目与管理员名单。
func (s *Store) MapGroup(projectID, workspaceID, groupID string, dispatchAdmins []string) (ProjectGroup, error) {
	if s == nil || s.closed.Load() {
		return ProjectGroup{}, errors.New("state 未初始化")
	}
	if projectID == "" || workspaceID == "" || groupID == "" {
		return ProjectGroup{}, errors.New("project_id、workspace_id、group_id 均不能为空")
	}
	project, ok, err := s.GetProject(projectID)
	if err != nil {
		return ProjectGroup{}, err
	}
	if !ok {
		return ProjectGroup{}, fmt.Errorf("%w：%s", ErrProjectNotFound, projectID)
	}
	if project.Status != ProjectStatusActive {
		return ProjectGroup{}, fmt.Errorf("%w：%s", ErrProjectArchived, projectID)
	}
	// 查同平台同群是否已有别的 workspace 映射。
	var platform string
	_ = s.db.Raw(`SELECT platform FROM workspace_profile WHERE workspace_id = ?`, workspaceID).Scan(&platform).Error
	if platform != "" {
		var peerWorkspace string
		err := s.db.Raw(`SELECT pg.workspace_id FROM project_groups pg
			JOIN workspace_profile wp ON wp.workspace_id = pg.workspace_id
			WHERE pg.group_id = ? AND wp.platform = ? AND pg.workspace_id <> ?
			LIMIT 1`, groupID, platform, workspaceID).Scan(&peerWorkspace).Error
		if err == nil && peerWorkspace != "" {
			return ProjectGroup{}, fmt.Errorf("%w：群 %s 已由工作空间 %s 映射", ErrGroupMappedByPeer, groupID, peerWorkspace)
		}
	}
	// 本群本身不允许挂在另一个项目下。
	var existing ProjectGroup
	err = s.db.Where("workspace_id = ? AND group_id = ?", workspaceID, groupID).First(&existing).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return ProjectGroup{}, err
	}
	now := time.Now().Unix()
	admins := encodeStringList(dispatchAdmins)
	if err == nil {
		if existing.ProjectID != projectID {
			// 移动到新项目：保留管理员，只有未显式提供时保留旧名单。
			if dispatchAdmins == nil {
				admins = existing.DispatchAdmins
			}
		} else if dispatchAdmins == nil {
			admins = existing.DispatchAdmins
		}
		res := s.db.Model(&ProjectGroup{}).
			Where("workspace_id = ? AND group_id = ?", workspaceID, groupID).
			Updates(map[string]any{
				"project_id": projectID, "dispatch_admins": admins, "updated_at": now,
			})
		if res.Error != nil {
			return ProjectGroup{}, res.Error
		}
		existing.ProjectID = projectID
		existing.DispatchAdmins = admins
		existing.UpdatedAt = now
		return existing, nil
	}
	row := ProjectGroup{
		ProjectID: projectID, WorkspaceID: workspaceID, GroupID: groupID,
		DispatchAdmins: admins, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.db.Create(&row).Error; err != nil {
		return ProjectGroup{}, err
	}
	return row, nil
}

// UnmapGroup 解除群映射；映射不存在时返回 ErrProjectGroupAbsent。
func (s *Store) UnmapGroup(workspaceID, groupID string) error {
	if s == nil || workspaceID == "" || groupID == "" {
		return nil
	}
	res := s.db.Where("workspace_id = ? AND group_id = ?", workspaceID, groupID).
		Delete(&ProjectGroup{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrProjectGroupAbsent
	}
	return nil
}

// ProjectOfGroup 查某个机器人在某个群映射到的项目（只返回 active 项目）。
func (s *Store) ProjectOfGroup(workspaceID, groupID string) (ProjectGroup, bool, error) {
	if s == nil || s.closed.Load() || workspaceID == "" || groupID == "" {
		return ProjectGroup{}, false, nil
	}
	var row ProjectGroup
	err := s.db.Where("workspace_id = ? AND group_id = ?", workspaceID, groupID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ProjectGroup{}, false, nil
	}
	if err != nil {
		s.noteFailure("读取群项目映射", err)
		return ProjectGroup{}, false, err
	}
	project, ok, err := s.GetProject(row.ProjectID)
	if err != nil {
		return ProjectGroup{}, false, err
	}
	if !ok || project.Status != ProjectStatusActive {
		return ProjectGroup{}, false, nil
	}
	return row, true, nil
}

// ListProjectGroups 列出群映射；projectID 为空时返回全部。
func (s *Store) ListProjectGroups(projectID string) ([]ProjectGroup, error) {
	if s == nil || s.closed.Load() {
		return []ProjectGroup{}, nil
	}
	q := s.db.Model(&ProjectGroup{}).Order("id ASC")
	if projectID != "" {
		q = q.Where("project_id = ?", projectID)
	}
	var rows []ProjectGroup
	if err := q.Find(&rows).Error; err != nil {
		s.noteFailure("列出群项目映射", err)
		return nil, err
	}
	return rows, nil
}

// ListActiveProjectGroups 列出所有挂在 active 项目下的群映射（按映射 ID 升序）。
// 供 projectworkspace worker 逐 (workspace_id, project_id, group_id) 群窗口同步。
func (s *Store) ListActiveProjectGroups() ([]ProjectGroup, error) {
	if s == nil || s.closed.Load() {
		return []ProjectGroup{}, nil
	}
	var rows []ProjectGroup
	err := s.db.Table("project_groups AS pg").
		Select("pg.id, pg.project_id, pg.workspace_id, pg.group_id, pg.dispatch_admins, pg.created_at, pg.updated_at").
		Joins("JOIN projects AS p ON p.project_id = pg.project_id").
		Where("p.status = ?", ProjectStatusActive).
		Order("pg.id ASC").
		Scan(&rows).Error
	if err != nil {
		s.noteFailure("列出活跃项目群映射", err)
		return nil, err
	}
	return rows, nil
}

// scopeMappedToActiveProject 校验 (workspace_id, group_id) 当前仍映射到指定 active 项目。
// 所有面向群窗口的资料/聊天/附件/图片查询都先用它收口，避免跨群或跨项目泄漏。
func (s *Store) scopeMappedToActiveProject(projectID, workspaceID, groupID string) (bool, error) {
	if s == nil || s.closed.Load() || projectID == "" || workspaceID == "" || groupID == "" {
		return false, nil
	}
	pg, ok, err := s.ProjectOfGroup(workspaceID, groupID)
	if err != nil {
		return false, err
	}
	return ok && pg.ProjectID == projectID, nil
}
