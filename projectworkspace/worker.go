// Package projectworkspace 把项目知识投影到 harness 群窗口工作区，供 DSH 直接读文件。
//
// 后台 worker 与 groupfiles.Worker 类似：启动时全量扫描一次，之后定时（默认 2 分钟）增量同步；
// 按 active 项目的 (workspace_id, project_id, group_id) 群窗口逐个同步，窗口之间互不影响。同步内容：
//
//	projects/<workspace_id>/<project_id>/<group_ref>/code/        repo_url 的 git 浅克隆/更新（可写区）
//	projects/<workspace_id>/<project_id>/<group_ref>/output/      任务产物目录
//	projects/<workspace_id>/<project_id>/<group_ref>/knowledge/  当前群窗口资料区（按只读约定）
//	  files/     当前群窗口已下载群文件（硬链接/复制 + manifest）
//	  images/    当前群窗口已下载群图片（硬链接/复制 + manifest + 描述）
//	  docs/      object_storage 对象存储文档增量同步（逐窗口各一份；云 harness 也可直接走 MCP 文档工具）
//	  manifest.json / .sync.json
package projectworkspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"good-review-master/apppath"
	"good-review-master/config"
	harnessmgr "good-review-master/harness"
	"good-review-master/logutil"
	"good-review-master/secretbox"
	"good-review-master/state"
)

const (
	defaultSyncInterval  = 2 * time.Minute
	managedStateFileName = ".projectworkspace-managed.json"
)

// Worker 项目知识工作区投影 worker。
type Worker struct {
	store         *state.Store
	cfg           config.Snapshot
	workspaceRoot string
	now           func() time.Time
	scanInterval  time.Duration

	locks sync.Map // workspace_id\x00project_id\x00group_id -> *sync.Mutex
}

// New 构造项目工作区 worker。workspaceRoot 为空时按 harness.workspace_root 解析（与 DSH 共用根目录）。
func New(store *state.Store, cfg config.Snapshot, workspaceRoot string) *Worker {
	return &Worker{
		store:         store,
		cfg:           cfg,
		workspaceRoot: strings.TrimSpace(workspaceRoot),
		now:           time.Now,
		scanInterval:  defaultSyncInterval,
	}
}

// Run 启动后台同步循环，直到 ctx 取消。
func (w *Worker) Run(ctx context.Context) {
	if w == nil || w.store == nil || w.cfg == nil {
		return
	}
	interval := w.scanInterval
	if interval <= 0 {
		interval = defaultSyncInterval
	}
	root := w.root()
	if root == "" {
		logutil.Warn("项目工作区同步 worker 未启动：workspace_root 为空")
		return
	}
	logutil.Info("项目工作区同步 worker 已启动", "interval", interval.String(), "root", root)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	w.scanAndLog(ctx, true)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.scanAndLog(ctx, false)
		}
	}
}

func (w *Worker) scanAndLog(ctx context.Context, first bool) {
	synced, failed := w.SyncOnce(ctx)
	if first || failed > 0 {
		logutil.Info("项目工作区同步扫描完成", "synced", synced, "failed", failed)
	}
}

// windowRel 返回窗口相对 workspace 根的受管路径（/ 分隔）：projects/<ws>/<project>/<group_ref>。
// groupSeg 是群短号 g<groups.id>（如 g12）；路径分段统一按 PathSegment 清洗，与插件 safePathSegment 对齐。
func windowRel(mapping state.ProjectGroup, groupSeg string) (string, bool) {
	wsRaw := strings.TrimSpace(mapping.WorkspaceID)
	projRaw := strings.TrimSpace(mapping.ProjectID)
	groupSeg = strings.TrimSpace(groupSeg)
	if wsRaw == "" || projRaw == "" || groupSeg == "" {
		return "", false
	}
	ws := PathSegment(wsRaw, "workspace")
	proj := PathSegment(projRaw, "project")
	group := PathSegment(groupSeg, "group")
	if ws != wsRaw || proj != projRaw {
		logutil.Warn("项目工作区路径分段包含非法字符，已按规则清洗",
			"workspace_id", wsRaw, "project_id", projRaw, "group_ref", groupSeg)
	}
	return ProjectsDirName + "/" + ws + "/" + proj + "/" + group, true
}

// SyncOnce 扫描全部 active 项目的群映射，逐个窗口同步；归档项目保留目录不更新，
// 已删除项目或移除映射的窗口清理目录。
func (w *Worker) SyncOnce(ctx context.Context) (synced, failed int) {
	if w == nil || w.store == nil || w.cfg == nil {
		return 0, 0
	}
	root := w.root()
	if root == "" {
		return 0, 0
	}
	projects, err := w.store.ListProjects(true)
	if err != nil {
		logutil.Warn("项目工作区同步列出项目失败", "err", err)
		return 0, 0
	}
	projectByID := make(map[string]state.Project, len(projects))
	for _, project := range projects {
		projectByID[project.ProjectID] = project
	}
	mappings, err := w.store.ListProjectGroups("")
	if err != nil {
		logutil.Warn("项目工作区同步列出群映射失败", "err", err)
		return 0, 0
	}
	type windowTask struct {
		mapping  state.ProjectGroup
		project  state.Project
		groupSeg string
	}
	keep := make(map[string]struct{}, len(mappings))
	tasks := make([]windowTask, 0, len(mappings))
	for _, mapping := range mappings {
		project, exists := projectByID[mapping.ProjectID]
		if !exists {
			// 项目已删除但映射残留时不再保留/同步该窗口。
			continue
		}
		groupSeg := GroupDirSegment(w.store, mapping.WorkspaceID, mapping.GroupID)
		rel, ok := windowRel(mapping, groupSeg)
		if !ok {
			if project.Status == state.ProjectStatusActive {
				failed++
				logutil.Warn("项目工作区同步跳过非法群窗口映射",
					"workspace", mapping.WorkspaceID, "project", mapping.ProjectID, "group", mapping.GroupID)
			}
			continue
		}
		keep[rel] = struct{}{}
		if project.Status == state.ProjectStatusActive {
			tasks = append(tasks, windowTask{mapping: mapping, project: project, groupSeg: groupSeg})
		}
	}
	for _, task := range tasks {
		if ctx.Err() != nil {
			break
		}
		unlock := w.lockWindow(task.mapping)
		err := w.syncWindow(ctx, root, task.project, task.mapping, task.groupSeg)
		unlock()
		if err != nil {
			failed++
			logutil.Warn("群窗口工作区同步失败",
				"workspace", task.mapping.WorkspaceID,
				"project", task.mapping.ProjectID,
				"group", task.mapping.GroupID, "err", err)
			continue
		}
		synced++
	}
	// 清理放在同步之后：syncWindow 会先把旧布局（平台 group_id 目录）迁移成群短号目录，
	// 再清理已不在 keep 中的历史窗口目录，避免旧目录内容在迁移前被删掉。
	w.cleanupOrphans(root, keep)
	w.cleanupLegacyLayout(root, keep)
	return synced, failed
}

// SyncProject 立即同步指定 active 项目的全部群窗口（可被外部触发调用）。
func (w *Worker) SyncProject(ctx context.Context, projectID string) error {
	if w == nil || w.store == nil || w.cfg == nil {
		return nil
	}
	root := w.root()
	if root == "" || strings.TrimSpace(projectID) == "" {
		return nil
	}
	project, ok, err := w.store.GetProject(projectID)
	if err != nil {
		return err
	}
	if !ok || project.Status != state.ProjectStatusActive {
		return nil
	}
	mappings, err := w.store.ListProjectGroups(projectID)
	if err != nil {
		return err
	}
	errs := make([]string, 0)
	for _, mapping := range mappings {
		if ctx.Err() != nil {
			break
		}
		groupSeg := GroupDirSegment(w.store, mapping.WorkspaceID, mapping.GroupID)
		if _, ok := windowRel(mapping, groupSeg); !ok {
			errs = append(errs, fmt.Sprintf("群窗口映射非法：%s/%s/%s", mapping.WorkspaceID, mapping.ProjectID, mapping.GroupID))
			continue
		}
		unlock := w.lockWindow(mapping)
		err := w.syncWindow(ctx, root, project, mapping, groupSeg)
		unlock()
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s/%s: %v", mapping.WorkspaceID, mapping.GroupID, err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "；"))
	}
	return nil
}

func (w *Worker) lockWindow(mapping state.ProjectGroup) func() {
	key := mapping.WorkspaceID + "\x00" + mapping.ProjectID + "\x00" + mapping.GroupID
	value, _ := w.locks.LoadOrStore(key, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// isEmptyWindowShell 判断目录是否只是插件预建的空窗口壳（仅含空的 code/output/knowledge）。
// 用于旧目录迁移时：若新目录已被插件抢先建成空壳，可安全删掉空壳再把旧目录改名过来。
func isEmptyWindowShell(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	allowed := map[string]bool{CodeDirName: true, OutputDirName: true, KnowledgeDirName: true}
	for _, entry := range entries {
		if !entry.IsDir() || !allowed[entry.Name()] {
			return false
		}
		children, err := os.ReadDir(filepath.Join(dir, entry.Name()))
		if err != nil || len(children) > 0 {
			return false
		}
	}
	return true
}

// migrateLegacyGroupDir 把旧布局 <root>/projects/<ws>/<proj>/<平台 group_id>/ 整体改名到
// <group_ref> 目录，保留 code/output/knowledge；旧目录不存在时不动。
func (w *Worker) migrateLegacyGroupDir(root string, mapping state.ProjectGroup, groupSeg string) {
	oldSeg := PathSegment(mapping.GroupID, "group")
	if oldSeg == "" || oldSeg == groupSeg {
		return
	}
	newDir := WindowDir(root, mapping.WorkspaceID, mapping.ProjectID, groupSeg)
	oldDir := WindowDir(root, mapping.WorkspaceID, mapping.ProjectID, oldSeg)
	if info, err := os.Stat(oldDir); err != nil || !info.IsDir() {
		return
	}
	if _, err := os.Stat(newDir); err == nil {
		if !isEmptyWindowShell(newDir) {
			return
		}
		if err := removeDir(newDir); err != nil {
			logutil.Warn("迁移群窗口工作区目录失败：清理空的新目录失败", "dir", newDir, "err", err)
			return
		}
	} else if !os.IsNotExist(err) {
		return
	}
	if err := os.MkdirAll(filepath.Dir(newDir), 0o755); err != nil {
		logutil.Warn("迁移群窗口工作区目录失败：创建父目录失败", "dir", newDir, "err", err)
		return
	}
	if err := os.Rename(oldDir, newDir); err != nil {
		logutil.Warn("迁移群窗口工作区目录失败", "from", oldDir, "to", newDir, "err", err)
		return
	}
	logutil.Info("已迁移群窗口工作区目录到群短号", "from", oldDir, "to", newDir)
}

func (w *Worker) syncWindow(ctx context.Context, root string, project state.Project, mapping state.ProjectGroup, groupSeg string) error {
	projectID := project.ProjectID
	workspaceID := mapping.WorkspaceID
	groupID := mapping.GroupID
	w.migrateLegacyGroupDir(root, mapping, groupSeg)
	windowDir := WindowDir(root, workspaceID, projectID, groupSeg)
	knowledgeDir := KnowledgeDir(root, workspaceID, projectID, groupSeg)
	if err := os.MkdirAll(knowledgeDir, 0o755); err != nil {
		return fmt.Errorf("创建群窗口 knowledge 目录失败：%w", err)
	}
	for _, sub := range []string{OutputDirName, CodeDirName} {
		if err := os.MkdirAll(filepath.Join(windowDir, sub), 0o755); err != nil {
			return fmt.Errorf("创建群窗口 %s 目录失败：%w", sub, err)
		}
	}

	manifestPath := filepath.Join(knowledgeDir, ManifestFileName)
	statePath := filepath.Join(knowledgeDir, SyncStateFileName)
	var prevManifest Manifest
	if !readJSON(manifestPath, &prevManifest) {
		prevManifest = Manifest{
			WorkspaceID: workspaceID, ProjectID: projectID, GroupID: groupID,
			Files: []ManifestEntry{}, Images: []ManifestEntry{}, Docs: []ManifestEntry{},
		}
	}
	var prevState SyncState
	if !readJSON(statePath, &prevState) {
		prevState = SyncState{
			WorkspaceID: workspaceID, ProjectID: projectID, GroupID: groupID,
			Sources: map[string]SourceState{},
		}
	}
	prevSource := func(name string) SourceState {
		if prevState.Sources == nil {
			return SourceState{}
		}
		return prevState.Sources[name]
	}

	now := w.now().Unix()
	knowledge := project.KnowledgeConfig()
	plainKnowledge, credDecErr := state.DecryptProjectKnowledgeSecrets(knowledge, secretbox.DeriveKey(w.credentialPassphrase()))

	filesEntries, filesErr := syncProjectFiles(w.store, w.filesRoot(), root, projectID, workspaceID, groupID, groupSeg)
	imagesEntries, imagesErr := syncProjectImages(w.store, w.filesRoot(), root, projectID, workspaceID, groupID, groupSeg)
	codePrev := prevSource(SourceCode)
	var (
		docsEntries []ManifestEntry
		docsErr     error
		codeEntry   *ManifestEntry
		codeState   SourceState
	)
	if credDecErr != nil {
		credErr := fmt.Errorf("项目凭据解密失败：%w", credDecErr)
		docsEntries, docsErr = priorDocs(&prevManifest), credErr
		codeState = SourceState{OK: false, Error: credErr.Error()}
	} else {
		docsEntries, docsErr = syncProjectDocs(ctx, plainKnowledge, &prevManifest, root, projectID, workspaceID, groupSeg)
		codeEntry, codeState = syncProjectCode(ctx, plainKnowledge, codePrev, &prevManifest, root, projectID, workspaceID, groupSeg)
	}
	// repo_url 清空时 syncProjectCode 会删除旧工作副本；窗口仍固定保留空 code/ 目录。
	codeDir := filepath.Join(windowDir, CodeDirName)
	if _, err := os.Stat(codeDir); os.IsNotExist(err) {
		if mkErr := os.MkdirAll(codeDir, 0o755); mkErr != nil && codeState.OK {
			codeState.OK = false
			codeState.Error = fmt.Sprintf("重建群窗口 code 目录失败：%v", mkErr)
		}
	}

	sources := map[string]SourceState{}
	filesState := SourceState{OK: filesErr == nil, Count: len(filesEntries)}
	if filesErr != nil {
		filesState.Error = filesErr.Error()
		filesState.LastSyncAt = prevSource(SourceFiles).LastSyncAt
	} else {
		filesState.LastSyncAt = now
	}
	sources[SourceFiles] = filesState

	imagesState := SourceState{OK: imagesErr == nil, Count: len(imagesEntries)}
	if imagesErr != nil {
		imagesState.Error = imagesErr.Error()
		imagesState.LastSyncAt = prevSource(SourceImages).LastSyncAt
	} else {
		imagesState.LastSyncAt = now
	}
	sources[SourceImages] = imagesState

	docsState := SourceState{OK: docsErr == nil, Count: len(docsEntries)}
	if knowledge.Type == state.KnowledgeTypeObjectStorage {
		if knowledge.Storage != nil {
			docsState.SourcePath = knowledge.Storage.StorageURI()
		}
	}
	if docsErr != nil {
		docsState.Error = docsErr.Error()
		docsState.LastSyncAt = prevSource(SourceDocs).LastSyncAt
	} else {
		docsState.LastSyncAt = now
	}
	sources[SourceDocs] = docsState

	if codeState.OK {
		codeState.Error = ""
		codeState.LastSyncAt = now
	} else {
		codeState.LastSyncAt = codePrev.LastSyncAt
	}
	sources[SourceCode] = codeState

	if filesEntries == nil {
		filesEntries = []ManifestEntry{}
	}
	if imagesEntries == nil {
		imagesEntries = []ManifestEntry{}
	}
	if docsEntries == nil {
		docsEntries = []ManifestEntry{}
	}
	manifest := Manifest{
		WorkspaceID: workspaceID,
		ProjectID:   projectID,
		GroupID:     groupID,
		GeneratedAt: now,
		Files:       filesEntries,
		Images:      imagesEntries,
		Docs:        docsEntries,
		Code:        codeEntry,
	}
	stateDoc := SyncState{
		WorkspaceID: workspaceID,
		ProjectID:   projectID,
		GroupID:     groupID,
		UpdatedAt:   now,
		Sources:     sources,
	}
	if err := writeJSONAtomic(manifestPath, manifest, 0o644); err != nil {
		return fmt.Errorf("写入 manifest.json 失败：%w", err)
	}
	if err := writeJSONAtomic(statePath, stateDoc, 0o644); err != nil {
		return fmt.Errorf("写入 .sync.json 失败：%w", err)
	}
	errs := make([]string, 0, 4)
	if filesErr != nil {
		errs = append(errs, "files: "+filesErr.Error())
	}
	if imagesErr != nil {
		errs = append(errs, "images: "+imagesErr.Error())
	}
	if docsErr != nil {
		errs = append(errs, "docs: "+docsErr.Error())
	}
	if !codeState.OK {
		errs = append(errs, "code: "+codeState.Error)
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "；"))
	}
	return nil
}

func (w *Worker) credentialPassphrase() string {
	if w != nil && w.cfg != nil {
		if cfg := w.cfg(); cfg != nil {
			if pass := strings.TrimSpace(cfg.CredentialKey); pass != "" {
				return pass
			}
			return cfg.JWTSecret
		}
	}
	return ""
}

func (w *Worker) root() string {
	root := strings.TrimSpace(w.workspaceRoot)
	if root == "" {
		configured := ""
		if w.cfg != nil {
			if cfg := w.cfg(); cfg != nil {
				configured = cfg.Harness.WorkspaceRoot
			}
		}
		root = harnessmgr.ResolveWorkspaceRoot(apppath.ExeDir(), configured)
	}
	if !filepath.IsAbs(root) {
		if abs, err := filepath.Abs(root); err == nil {
			root = abs
		}
	}
	return filepath.Clean(root)
}

// filesRoot 与 groupfiles.resolveRoot 保持一致：files.root 相对程序工作目录解析。
func (w *Worker) filesRoot() string {
	root := ""
	if w.cfg != nil {
		if cfg := w.cfg(); cfg != nil {
			root = strings.TrimSpace(cfg.Files.StorageRoot)
		}
	}
	if root == "" {
		root = "data/files"
	}
	if !filepath.IsAbs(root) {
		root = filepath.Join(apppath.ExeDir(), root)
	}
	if abs, err := filepath.Abs(root); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(root)
}

// cleanupOrphans 删除已不在 keep 集合中的受管群窗口目录；归档项目仍在 keep 中，目录会保留。
// 只清理曾经受管且符合 projects/<ws>/<project>/<group> 结构的窗口目录，避免误删其他目录。
func (w *Worker) cleanupOrphans(root string, keep map[string]struct{}) {
	managedPath := filepath.Join(root, managedStateFileName)
	var prior managedState
	_ = readJSON(managedPath, &prior)
	seen := make(map[string]struct{}, len(prior.Windows))
	for _, rel := range prior.Windows {
		if _, dup := seen[rel]; dup {
			continue
		}
		seen[rel] = struct{}{}
		if !validManagedWindowRel(rel) {
			continue
		}
		if _, still := keep[rel]; still {
			continue
		}
		dir := filepath.Join(root, filepath.FromSlash(rel))
		if !withinDir(filepath.Join(root, ProjectsDirName), dir) {
			continue
		}
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			// 已被迁移到新群短号目录（或人工移走），无需再删。
			continue
		}
		if err := removeDir(dir); err != nil {
			logutil.Warn("清理已移除群窗口的工作区目录失败", "window", rel, "err", err)
		} else {
			logutil.Info("已清理移除的群窗口工作区目录", "window", rel)
		}
	}
	next := make([]string, 0, len(keep))
	for rel := range keep {
		next = append(next, rel)
	}
	sort.Strings(next)
	_ = writeJSONAtomic(managedPath, managedState{Windows: next}, 0o644)
}

func validManagedWindowRel(rel string) bool {
	parts := strings.Split(rel, "/")
	if len(parts) != 4 || parts[0] != ProjectsDirName {
		return false
	}
	for _, part := range parts[1:] {
		if !SafeSegment(part) {
			return false
		}
	}
	return true
}

// cleanupLegacyLayout 清理旧二维布局遗留（不再被当前映射引用）：
//   - 根目录 knowledge/（旧布局 Go 投影区，现已在各群窗口 cwd 内）；
//   - projects/ 下不属于当前任何群窗口的 workspace_id 一级目录（旧布局的 projects/<project_id>/）。
//
// 只处理 workspace 根下由本程序约定的这两个传统位置，不动 groups/ 兜底目录。
func (w *Worker) cleanupLegacyLayout(root string, keep map[string]struct{}) {
	legacyKnowledge := filepath.Join(root, KnowledgeDirName)
	if info, err := os.Stat(legacyKnowledge); err == nil && info.IsDir() {
		if err := removeDir(legacyKnowledge); err != nil {
			logutil.Warn("清理旧布局 knowledge 目录失败", "dir", legacyKnowledge, "err", err)
		} else {
			logutil.Info("已清理旧布局 knowledge 目录", "dir", legacyKnowledge)
		}
	}

	workspaces := make(map[string]struct{})
	for rel := range keep {
		parts := strings.Split(rel, "/")
		if len(parts) == 4 && parts[0] == ProjectsDirName {
			workspaces[parts[1]] = struct{}{}
		}
	}
	projectsRoot := filepath.Join(root, ProjectsDirName)
	entries, err := os.ReadDir(projectsRoot)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if _, still := workspaces[name]; still {
			continue
		}
		dir := filepath.Join(projectsRoot, name)
		if !withinDir(projectsRoot, dir) {
			continue
		}
		if err := removeDir(dir); err != nil {
			logutil.Warn("清理旧布局项目目录失败", "dir", dir, "err", err)
		} else {
			logutil.Info("已清理旧布局项目目录", "dir", dir)
		}
	}
}
