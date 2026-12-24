import { test, expect } from '@playwright/test'
import { loginToken, authHeaders } from './helpers'

// 今天新增的管理端接口冒烟：
//   - group_settings：查询（缺省值 + 已配置值）、部分更新、字段校验
//   - workspace_settings：账号级 record_only
//   - projects / project_groups：项目 CRUD、knowledge/publish 校验、群映射与冲突/不存在错误
const WS = 'qq_official_bot_1906xxxx'
const GID = '10001'
const PID = 'e2e-smoke-project'

test('super-agent 管理端接口冒烟：群配置、账号配置、项目与群映射', async ({ request }) => {
  const token = await loginToken(request)
  const headers = authHeaders(token)

  // ---- 群配置：global-setup 已给 10001 打开 chat_enabled ----
  let res = await request.get(`/api/group-settings?workspace_id=${WS}`, { headers })
  expect(res.status()).toBe(200)
  let body = await res.json()
  expect(body.code).toBe(200)

  let group = (body.data.settings || []).find((s: any) => s.group_id === GID)
  expect(group, '群 10001 应出现在群配置列表里').toBeTruthy()
  expect(group.chat_enabled).toBe(true)
  expect(group.task_enabled).toBe(false)

  // 缺 workspace_id：业务码拒绝，但 HTTP 仍是 200
  res = await request.get('/api/group-settings', { headers })
  body = await res.json()
  expect(res.status()).toBe(200)
  expect(body.code).toBe(60007)

  // 部分更新：chat_enabled 与 command_admins 一起改
  res = await request.put(`/api/group-settings/${WS}/${GID}`, {
    headers,
    data: { chat_enabled: false, command_admins: ['u1', '*'] },
  })
  body = await res.json()
  expect(body.code).toBe(200)

  res = await request.get(`/api/group-settings?workspace_id=${WS}`, { headers })
  body = await res.json()
  group = (body.data.settings || []).find((s: any) => s.group_id === GID)
  expect(group.chat_enabled).toBe(false)
  expect(group.command_admins).toEqual(['u1', '*'])

  // 恢复 chat_enabled，避免影响同进程后续断言
  res = await request.put(`/api/group-settings/${WS}/${GID}`, {
    headers,
    data: { chat_enabled: true },
  })
  expect((await res.json()).code).toBe(200)

  // 空更新：至少给一个字段
  res = await request.put(`/api/group-settings/${WS}/${GID}`, { headers, data: {} })
  body = await res.json()
  expect(res.status()).toBe(200)
  expect(body.code).toBe(60007)

  // ---- 账号配置：record_only 开/关 ----
  res = await request.get('/api/workspace-settings', { headers })
  body = await res.json()
  expect(body.code).toBe(200)
  let wsSetting = (body.data.settings || []).find((s: any) => s.workspace_id === WS)
  expect(wsSetting, '当前账号应出现在账号配置列表里').toBeTruthy()
  expect(wsSetting.record_only).toBe(false)

  res = await request.put(`/api/workspace-settings/${WS}`, {
    headers,
    data: { record_only: true },
  })
  expect((await res.json()).code).toBe(200)

  res = await request.get('/api/workspace-settings', { headers })
  body = await res.json()
  wsSetting = (body.data.settings || []).find((s: any) => s.workspace_id === WS)
  expect(wsSetting.record_only).toBe(true)

  res = await request.put(`/api/workspace-settings/${WS}`, {
    headers,
    data: { record_only: false },
  })
  expect((await res.json()).code).toBe(200)

  // ---- 项目 CRUD + knowledge/publish 配置 ----
  res = await request.post('/api/projects', {
    headers,
    data: {
      project_id: PID,
      name: 'E2E 冒烟项目',
      description: '冒烟测试',
      knowledge: {
        type: 'object_storage',
        storage: {
          provider: 'minio',
          endpoint: 'http://127.0.0.1:9000',
          bucket: 'e2e-docs',
          prefix: 'docs',
          access_key_id: 'e2e-ak',
          secret_access_key: 'e2e-sk',
        },
      },
      publish: { provider: 'feishu_docs', folder_token: 'fld_e2e', permission_scope: 'tenant_readable' },
    },
  })
  body = await res.json()
  expect(body.code).toBe(200)
  expect(body.data.project.project_id).toBe(PID)
  expect(body.data.project.name).toBe('E2E 冒烟项目')
  expect(body.data.project.knowledge.type).toBe('object_storage')
  expect(body.data.project.knowledge.storage.bucket).toBe('e2e-docs')
  expect(body.data.project.knowledge.storage.has_secret_key).toBe(true)
  expect(body.data.project.publish.provider).toBe('feishu_docs')
  expect(body.data.project.publish.permission_scope).toBe('tenant_readable')

  res = await request.get('/api/projects', { headers })
  body = await res.json()
  expect((body.data.projects || []).some((p: any) => p.project_id === PID)).toBe(true)

  // 项目参数校验：非法 knowledge type
  res = await request.post('/api/projects', {
    headers,
    data: { project_id: 'e2e-bad-project', knowledge: { type: 'bad' } },
  })
  body = await res.json()
  expect(res.status()).toBe(200)
  expect(body.code).toBe(60005)

  // 部分更新
  res = await request.put(`/api/projects/${PID}`, {
    headers,
    data: { name: 'E2E 冒烟项目 v2', description: '已更新' },
  })
  body = await res.json()
  expect(body.code).toBe(200)
  expect(body.data.project.name).toBe('E2E 冒烟项目 v2')

  // ---- 群映射 ----
  res = await request.post(`/api/projects/${PID}/groups`, {
    headers,
    data: { workspace_id: WS, group_id: GID, dispatch_admins: ['u1'] },
  })
  body = await res.json()
  expect(body.code).toBe(200)
  expect(body.data.group.project_id).toBe(PID)
  expect(body.data.group.dispatch_admins).toEqual(['u1'])

  // 映射后群配置视图带上所属项目
  res = await request.get(`/api/group-settings?workspace_id=${WS}`, { headers })
  body = await res.json()
  group = (body.data.settings || []).find((s: any) => s.group_id === GID)
  expect(group.project_id).toBe(PID)
  expect(group.dispatch_admins).toEqual(['u1'])

  // 映射不存在的项目 -> 60004
  res = await request.post('/api/projects/not-exists/groups', {
    headers,
    data: { workspace_id: WS, group_id: GID },
  })
  body = await res.json()
  expect(res.status()).toBe(200)
  expect(body.code).toBe(60004)

  // 解除映射
  res = await request.delete(`/api/projects/${PID}/groups/${WS}/${GID}`, { headers })
  body = await res.json()
  expect(body.code).toBe(200)

  res = await request.get(`/api/group-settings?workspace_id=${WS}`, { headers })
  body = await res.json()
  group = (body.data.settings || []).find((s: any) => s.group_id === GID)
  expect(group.project_id).toBe('')

  // 归档后群映射拒绝（ErrProjectArchived -> 60005）
  res = await request.post(`/api/projects/${PID}/archive`, { headers })
  body = await res.json()
  expect(body.code).toBe(200)
  expect(body.data.project.status).toBe('archived')

  res = await request.post(`/api/projects/${PID}/groups`, {
    headers,
    data: { workspace_id: WS, group_id: GID },
  })
  body = await res.json()
  expect(body.code).toBe(60005)

  // 清理：删除项目
  res = await request.delete(`/api/projects/${PID}`, { headers })
  expect((await res.json()).code).toBe(200)

  res = await request.get(`/api/projects/${PID}`, { headers })
  body = await res.json()
  expect(body.code).toBe(60004)
})
