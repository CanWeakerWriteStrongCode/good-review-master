package knowledge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"good-review-master/mcpserver"
	"good-review-master/objectstore"
	"good-review-master/secretbox"
	"good-review-master/state"
)

// 对象存储云文档读取参数（云 harness 经 MCP 工具直接访问，无需本地挂载目录）。
const (
	defaultDocListLimit   = 50
	maxDocListLimit       = 200
	defaultDocSearchLimit = 30
	maxDocSearchLimit     = 100
	defaultDocReadChars   = 12000
	maxDocReadChars       = 50000
	maxDocReadFileBytes   = 8 << 20
	maxDocSearchScanFile  = 2 << 20   // 单文件超过 2MB 只按文件名检索，不扫正文
	maxDocSearchScanHead  = 512 << 10 // 正文检索只取每文件前 512KB，控制延迟与开销
	maxDocSearchList      = 500       // 单次检索最多检查的对象列表条数
	maxDocSearchFetch     = 100       // 单次检索最多下载正文的文件数
	docListCacheTTL       = 30 * time.Second
	docObjCacheTTL        = 30 * time.Second
	docObjCacheMaxItems   = 128
)

type docListCacheItem struct {
	at   time.Time
	docs []objectstore.ObjectInfo
}

type docObjCacheItem struct {
	at   time.Time
	data []byte
}

func (s *Service) credentialPassphrase() string {
	if s != nil && s.cfg != nil {
		if cfg := s.cfg(); cfg != nil {
			if pass := strings.TrimSpace(cfg.CredentialKey); pass != "" {
				return pass
			}
			return cfg.JWTSecret
		}
	}
	return ""
}

// docClientForScope 按 scope 解析所属项目（复用群/项目映射校验），读取并解密该项目的对象存储配置。
// 返回 S3 客户端与文档根前缀（带末尾 /）；凭据只在服务端内存中使用，不下发给 harness。
func (s *Service) docClientForScope(scope mcpserver.KnowledgeScope) (*objectstore.Client, state.ProjectObjectStorage, error) {
	resolved, err := s.Resolve(scope)
	if err != nil {
		return nil, state.ProjectObjectStorage{}, err
	}
	project, ok, err := s.store.GetProject(resolved.ProjectID)
	if err != nil {
		return nil, state.ProjectObjectStorage{}, err
	}
	if !ok {
		return nil, state.ProjectObjectStorage{}, errors.New("项目不存在")
	}
	kc := project.KnowledgeConfig()
	if kc.Type != state.KnowledgeTypeObjectStorage || kc.Storage == nil {
		return nil, state.ProjectObjectStorage{}, errors.New("当前项目未配置云对象存储文档（object_storage）")
	}
	dec, err := state.DecryptProjectKnowledgeSecrets(kc, secretbox.DeriveKey(s.credentialPassphrase()))
	if err != nil {
		return nil, state.ProjectObjectStorage{}, fmt.Errorf("对象存储凭据解密失败：%w", err)
	}
	st := *dec.Storage
	client, err := objectstore.New(objectstore.Config{
		Endpoint:        st.Endpoint,
		Region:          st.EffectiveRegion(),
		Bucket:          st.Bucket,
		AccessKeyID:     st.AccessKeyID,
		SecretAccessKey: st.SecretAccessKey,
		SecurityToken:   st.SecurityToken,
		PathStyle:       st.UsePathStyle(),
	})
	if err != nil {
		return nil, state.ProjectObjectStorage{}, err
	}
	return client, st, nil
}

func (s *Service) listObjectsCached(ctx context.Context, client *objectstore.Client, cacheKey, listPrefix string, limit int) ([]objectstore.ObjectInfo, error) {
	now := time.Now()
	fetchLimit := limit
	if fetchLimit < 100 {
		fetchLimit = 100 // 缓存一份稍大的列表，供后续分页/子前缀查询复用
	}
	keyWithLimit := fmt.Sprintf("%s#%d", cacheKey, fetchLimit)
	s.docCacheMu.Lock()
	if s.docListCache != nil {
		if hit, ok := s.docListCache[keyWithLimit]; ok && now.Sub(hit.at) < docListCacheTTL {
			out := append([]objectstore.ObjectInfo(nil), hit.docs...)
			s.docCacheMu.Unlock()
			return truncateObjectInfos(out, limit), nil
		}
	}
	s.docCacheMu.Unlock()

	items, err := client.ListObjects(ctx, listPrefix, fetchLimit)
	if err != nil {
		return nil, err
	}
	s.docCacheMu.Lock()
	if s.docListCache == nil {
		s.docListCache = make(map[string]docListCacheItem)
	}
	if len(s.docListCache) > 256 {
		s.docListCache = make(map[string]docListCacheItem)
	}
	s.docListCache[keyWithLimit] = docListCacheItem{at: now, docs: append([]objectstore.ObjectInfo(nil), items...)}
	s.docCacheMu.Unlock()
	return truncateObjectInfos(items, limit), nil
}

func (s *Service) getObjectCached(ctx context.Context, client *objectstore.Client, cacheKey, fullKey string, maxBytes int64) ([]byte, error) {
	now := time.Now()
	s.docCacheMu.Lock()
	if s.docObjCache != nil {
		if hit, ok := s.docObjCache[cacheKey]; ok && now.Sub(hit.at) < docObjCacheTTL {
			s.docCacheMu.Unlock()
			return hit.data, nil
		}
	}
	s.docCacheMu.Unlock()

	data, err := client.GetObject(ctx, fullKey, maxBytes)
	if err != nil {
		return nil, err
	}
	if len(data) <= 2<<20 { // 只缓存 <=2MB 的正文
		s.docCacheMu.Lock()
		if s.docObjCache == nil || len(s.docObjCache) >= docObjCacheMaxItems {
			s.docObjCache = make(map[string]docObjCacheItem)
		}
		s.docObjCache[cacheKey] = docObjCacheItem{at: now, data: data}
		s.docCacheMu.Unlock()
	}
	return data, nil
}

func truncateObjectInfos(items []objectstore.ObjectInfo, limit int) []objectstore.ObjectInfo {
	if len(items) > limit {
		return items[:limit]
	}
	return items
}

// cleanDocSubPath 校验模型传入的文档根目录内相对路径（或前缀），拒绝路径穿越。
func cleanDocSubPath(p string, allowEmpty bool) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		if allowEmpty {
			return "", nil
		}
		return "", errors.New("path 不能为空")
	}
	if strings.HasPrefix(p, "/") || strings.ContainsRune(p, '\\') || len(p) > 512 {
		return "", errors.New("path 必须是文档根目录内的相对路径，不能含反斜杠或以 / 开头")
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", errors.New("path 不能包含空目录段、. 或 ..")
		}
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("path 不能包含控制字符")
		}
	}
	return p, nil
}

func safeDocRelPath(rel string) bool {
	if _, err := cleanDocSubPath(rel, false); err != nil {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".git" {
			return false
		}
	}
	return true
}

func (s *Service) listObjectStoreDocs(ctx context.Context, scope mcpserver.KnowledgeScope, subPrefix string, limit int) ([]mcpserver.ProjectDocInfo, error) {
	subPrefix = strings.TrimSpace(subPrefix)
	if strings.HasPrefix(subPrefix, "/") {
		return nil, errors.New("prefix 必须是文档根目录下的相对前缀，不能以 / 开头")
	}
	cleaned, err := cleanDocSubPath(strings.TrimSuffix(subPrefix, "/"), true)
	if err != nil {
		return nil, err
	}
	if cleaned != "" && subPrefix != "" && strings.HasSuffix(subPrefix, "/") {
		cleaned += "/"
	}
	if limit <= 0 || limit > maxDocListLimit {
		limit = defaultDocListLimit
	}
	client, st, err := s.docClientForScope(scope)
	if err != nil {
		return nil, err
	}
	basePrefix := st.EffectivePrefix()
	cacheKey := clientCacheIdentity(st, "list") + basePrefix + cleaned
	objects, err := s.listObjectsCached(ctx, client, cacheKey, basePrefix+cleaned, limit)
	if err != nil {
		return nil, err
	}
	out := make([]mcpserver.ProjectDocInfo, 0, len(objects))
	for _, obj := range objects {
		if !strings.HasPrefix(obj.Key, basePrefix) {
			continue
		}
		rel := strings.TrimPrefix(obj.Key, basePrefix)
		if !strings.HasPrefix(rel, cleaned) || !safeDocRelPath(rel) {
			continue
		}
		info := mcpserver.ProjectDocInfo{
			Path: rel,
			Name: filepath.Base(rel),
			Size: obj.Size,
		}
		if !obj.LastModified.IsZero() {
			info.LastModified = obj.LastModified.Unix()
		}
		out = append(out, info)
	}
	return out, nil
}

// ListDocs 列出项目对象存储前缀下的文档（path 相对文档根目录）。
func (s *Service) ListDocs(ctx context.Context, scope mcpserver.KnowledgeScope, prefix string, limit int) ([]mcpserver.ProjectDocInfo, error) {
	return s.listObjectStoreDocs(ctx, scope, prefix, limit)
}

// ReadDoc 读取云对象存储中文档正文（UTF-8 文本），按 maxChars 截断。
func (s *Service) ReadDoc(ctx context.Context, scope mcpserver.KnowledgeScope, docPath string, maxChars int) (mcpserver.ProjectDocContent, error) {
	cleaned, err := cleanDocSubPath(docPath, false)
	if err != nil {
		return mcpserver.ProjectDocContent{}, err
	}
	client, st, err := s.docClientForScope(scope)
	if err != nil {
		return mcpserver.ProjectDocContent{}, err
	}
	fullKey := st.EffectivePrefix() + cleaned
	cacheKey := clientCacheIdentity(st, "get") + fullKey
	data, err := s.getObjectCached(ctx, client, cacheKey, fullKey, maxDocReadFileBytes)
	if err != nil {
		return mcpserver.ProjectDocContent{}, err
	}
	if !looksLikeTextDocument(cleaned, data) {
		return mcpserver.ProjectDocContent{}, fmt.Errorf("文档 %s 是二进制或非 UTF-8 文本格式，暂不支持直接读取正文（可先按名称引用或下载到工作区解析）", cleaned)
	}
	limit := maxChars
	if limit <= 0 {
		limit = defaultDocReadChars
	}
	if limit > maxDocReadChars {
		limit = maxDocReadChars
	}
	text, truncated := truncateRunes(string(data), limit)
	return mcpserver.ProjectDocContent{
		ProjectDocInfo: mcpserver.ProjectDocInfo{
			Path: cleaned,
			Name: filepath.Base(cleaned),
			Size: int64(len(data)),
		},
		Content:   text,
		Truncated: truncated,
	}, nil
}

// SearchDocs 检索项目对象存储文档：先匹配文件名/路径，再扫描文本类文档正文返回命中片段。
func (s *Service) SearchDocs(ctx context.Context, scope mcpserver.KnowledgeScope, query string, limit int) ([]mcpserver.ProjectDocInfo, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("query 不能为空")
	}
	if limit <= 0 || limit > maxDocSearchLimit {
		limit = defaultDocSearchLimit
	}
	client, st, err := s.docClientForScope(scope)
	if err != nil {
		return nil, err
	}
	basePrefix := st.EffectivePrefix()
	listKey := clientCacheIdentity(st, "list") + basePrefix
	objects, err := s.listObjectsCached(ctx, client, listKey, basePrefix, maxDocSearchList)
	if err != nil {
		return nil, err
	}
	// 排序保证稳定：路径字典序。
	sort.Slice(objects, func(i, j int) bool { return objects[i].Key < objects[j].Key })

	scanCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	qLower := strings.ToLower(query)
	results := make([]mcpserver.ProjectDocInfo, 0, limit)

	// 第一遍：文件名/路径命中（不下载内容）。
	var contentCandidates []string
	for _, obj := range objects {
		if !strings.HasPrefix(obj.Key, basePrefix) {
			continue
		}
		rel := strings.TrimPrefix(obj.Key, basePrefix)
		if !safeDocRelPath(rel) {
			continue
		}
		if strings.Contains(strings.ToLower(rel), qLower) {
			info := mcpserver.ProjectDocInfo{Path: rel, Name: filepath.Base(rel), Size: obj.Size}
			if !obj.LastModified.IsZero() {
				info.LastModified = obj.LastModified.Unix()
			}
			results = append(results, info)
			if len(results) >= limit {
				return results, nil
			}
		} else {
			contentCandidates = append(contentCandidates, obj.Key)
		}
	}

	// 第二遍：文本类候选正文检索（带单文件数与超时上限）。
	fetched := 0
	for _, fullKey := range contentCandidates {
		if len(results) >= limit || fetched >= maxDocSearchFetch || scanCtx.Err() != nil {
			break
		}
		rel := strings.TrimPrefix(fullKey, basePrefix)
		fetched++
		cacheKey := clientCacheIdentity(st, "get") + fullKey
		data, getErr := s.getObjectCached(scanCtx, client, cacheKey, fullKey, maxDocSearchScanFile)
		if getErr != nil || !looksLikeTextDocument(rel, data) {
			continue
		}
		snippet, ok := matchSnippet(string(data), query)
		if !ok {
			continue
		}
		results = append(results, mcpserver.ProjectDocInfo{
			Path:    rel,
			Name:    filepath.Base(rel),
			Size:    int64(len(data)),
			Snippet: snippet,
		})
	}
	return results, nil
}

func clientCacheIdentity(st state.ProjectObjectStorage, kind string) string {
	return st.Endpoint + "|" + st.Bucket + "|" + kind + "|"
}

func looksLikeTextDocument(name string, data []byte) bool {
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".pdf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".zip", ".gz", ".tar", ".7z",
		".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".ico", ".mp4", ".mp3", ".wav", ".mov":
		return false
	}
	head := data
	if len(head) > 8192 {
		head = head[:8192]
	}
	if bytes.ContainsRune(head, 0) || !utf8.Valid(data) {
		return false
	}
	return true
}

// matchSnippet 在正文里定位关键词（不区分大小写），返回 ±120 字符的上下文片段。
func matchSnippet(text, query string) (string, bool) {
	if len(text) > maxDocSearchScanHead {
		// 只截取前 512KB 对应的 rune（避免按字节截断切开 UTF-8 字符）。
		r := []rune(text)
		maxRunes := maxDocSearchScanHead / 2
		if maxRunes < 1 {
			maxRunes = 262144
		}
		if len(r) > maxRunes {
			text = string(r[:maxRunes])
		}
	}
	lowerRunes := []rune(strings.ToLower(text))
	qRunes := []rune(strings.ToLower(query))
	if len(qRunes) == 0 || len(lowerRunes) < len(qRunes) {
		return "", false
	}
	pos := -1
	for i := 0; i+len(qRunes) <= len(lowerRunes); i++ {
		match := true
		for j := range qRunes {
			if lowerRunes[i+j] != qRunes[j] {
				match = false
				break
			}
		}
		if match {
			pos = i
			break
		}
	}
	if pos < 0 {
		return "", false
	}
	allRunes := []rune(text)
	start := pos - 120
	if start < 0 {
		start = 0
	}
	end := pos + len(qRunes) + 120
	if end > len(allRunes) {
		end = len(allRunes)
	}
	prefix := ""
	suffix := ""
	if start > 0 {
		prefix = "…"
	}
	if end < len(allRunes) {
		suffix = "…"
	}
	return prefix + string(allRunes[start:end]) + suffix, true
}
