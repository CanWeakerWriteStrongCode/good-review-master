package knowledge

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"good-review-master/mcpserver"
	"good-review-master/secretbox"
	"good-review-master/state"
)

const branchListCacheTTL = 30 * time.Second

type branchCacheEntry struct {
	list    *RepoBranchList
	expires time.Time
}

// RepoBranchInfo 一个远端分支的短引用信息。
type RepoBranchInfo struct {
	Name   string `json:"name"`
	Commit string `json:"commit"`
}

// RepoBranchList 远端分支清单与默认分支。
type RepoBranchList struct {
	Branches      []RepoBranchInfo `json:"branches"`
	DefaultBranch string           `json:"default_branch,omitempty"`
}

// repoProjectForScope 校验 scope 与项目仓库配置，解密凭据用于本端 git 操作（ls-remote / 代理上游）。
func (s *Service) repoProjectForScope(scope mcpserver.KnowledgeScope) (state.ProjectKnowledgeConfig, *gitAuthEnv, error) {
	resolved, err := s.Resolve(scope)
	if err != nil {
		return state.ProjectKnowledgeConfig{}, nil, err
	}
	project, ok, err := s.store.GetProject(resolved.ProjectID)
	if err != nil {
		return state.ProjectKnowledgeConfig{}, nil, err
	}
	if !ok {
		return state.ProjectKnowledgeConfig{}, nil, errors.New("项目不存在")
	}
	kc := project.KnowledgeConfig()
	if strings.TrimSpace(kc.RepoURL) == "" {
		return state.ProjectKnowledgeConfig{}, nil, errors.New("当前项目未配置代码仓库（repo_url）；请在项目配置的知识来源里开启并填写代码仓库")
	}
	dec, err := state.DecryptProjectKnowledgeSecrets(kc, secretbox.DeriveKey(s.credentialPassphrase()))
	if err != nil {
		return state.ProjectKnowledgeConfig{}, nil, fmt.Errorf("仓库凭据解密失败：%w", err)
	}
	if err := state.ValidateRepoCredential(dec.RepoURL, dec.RepoCredential); err != nil {
		return state.ProjectKnowledgeConfig{}, nil, err
	}
	auth, err := buildGitAuth(dec.RepoURL, dec.RepoCredential)
	if err != nil {
		return state.ProjectKnowledgeConfig{}, nil, err
	}
	return dec, auth, nil
}

// ListProjectBranches 在 Go 服务端用项目凭据 ls-remote 查询远端分支清单（30s 缓存）。
func (s *Service) ListProjectBranches(ctx context.Context, scope mcpserver.KnowledgeScope) (*RepoBranchList, error) {
	kc, auth, err := s.repoProjectForScope(scope)
	if err != nil {
		return nil, err
	}
	defer auth.cleanup()

	resolved, err := s.Resolve(scope)
	if err != nil {
		return nil, err
	}
	cacheKey := resolved.ProjectID + "|" + kc.RepoURL
	s.branchCacheMu.Lock()
	if ent, ok := s.branchCache[cacheKey]; ok && time.Now().Before(ent.expires) {
		s.branchCacheMu.Unlock()
		return ent.list, nil
	}
	s.branchCacheMu.Unlock()

	out, err := gitAuthRun(ctx, "", auth, 60*time.Second, "ls-remote", "--symref", kc.RepoURL, "HEAD", "refs/heads/*")
	if err != nil {
		return nil, err
	}
	list := &RepoBranchList{Branches: []RepoBranchInfo{}}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "ref:") {
			parts := strings.Fields(line)
			if len(parts) >= 2 {
				name := strings.TrimPrefix(parts[1], "refs/heads/")
				if parts[len(parts)-1] == "HEAD" || strings.HasSuffix(parts[len(parts)-1], "/HEAD") {
					list.DefaultBranch = name
				}
			}
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.HasPrefix(fields[1], "refs/heads/") {
			continue
		}
		name := strings.TrimPrefix(fields[1], "refs/heads/")
		if name != "" {
			list.Branches = append(list.Branches, RepoBranchInfo{Name: name, Commit: fields[0]})
		}
	}
	sort.Slice(list.Branches, func(i, j int) bool { return list.Branches[i].Name < list.Branches[j].Name })
	s.branchCacheMu.Lock()
	if s.branchCache == nil {
		s.branchCache = map[string]branchCacheEntry{}
	}
	s.branchCache[cacheKey] = branchCacheEntry{list: list, expires: time.Now().Add(branchListCacheTTL)}
	s.branchCacheMu.Unlock()
	return list, nil
}
