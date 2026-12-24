import { i18n } from '@/locale'
import type {
  AccountInfo,
  AlertItem,
  BotStatus,
  GitProxyAudit,
  GroupInfo,
  GroupMemberView,
  GroupSettingView,
  Message,
  ObjectStorageConfig,
  ObjectStorageTestResult,
  ProjectGroupView,
  ProjectRequest,
  ProjectView,
  WorkspaceInfo,
  WorkspaceSettingView,
  APIResponse,
} from './types'

/** 模块级的接口报错文案同样走语言包，直接问全局实例（这里不是组件） */
function tt(key: string, named?: Record<string, unknown>): string {
  return i18n.global.t(key, named || {}) as string
}

export const BASE_URL = '/api'

export function getAuthHeader(): Record<string, string> {
  const token = localStorage.getItem('good_review_token')
  if (token) {
    return { Authorization: `Bearer ${token}` }
  }
  return {}
}

/**
 * 告诉后端这次响应用哪种语言。
 *
 * 带这个头之后，后端返回的错误文案已经是当前语言，前端直接弹即可；
 * 后端给已有语言补文案、改措辞都不需要前端重新发版。
 *
 * 不用标准的 Accept-Language：那个头浏览器会自动带上（值是浏览器/系统语言），
 * 和用户在这里选的容易打架，后端也就分不清该信哪个。
 */
export function getLangHeader(): Record<string, string> {
  return { 'X-Lang': i18n.global.locale.value }
}

/**
 * 401 的统一出口：清 token 并回登录页。
 *
 * 抽出来是因为还有第二个调用面——pprof 那几个端点返回的不是 {code,data} 信封
 * （有的是明文、有的是二进制），走不了 request<T>，只能自己调 uni.request。
 * 那种地方必须复用这里，否则 token 过期后不同入口的行为会不一致。
 */
export function handleUnauthorized(): never {
  localStorage.removeItem('good_review_token')
  uni.reLaunch({ url: '/pages/login/index' })
  throw new Error(tt('api.unauthorized'))
}

/** 拆信封：GET / POST / PUT / DELETE 共用同一套鉴权与错误判定。 */
function unwrapResponse<T>(res: UniApp.RequestSuccessCallbackResult | null): T {
  // 请求没到服务器（断网、超时）：没有 HTTP 响应，也就没有 msg 可弹
  if (!res) {
    throw new Error(tt('api.network'))
  }

  // 第一层：HTTP 状态码。非 200 表示请求没走完业务（鉴权拦下、网关挂了、路由不存在），
  // 这时候 body 可能根本不是 JSON，不要去解构它。
  if (res.statusCode === 401) {
    handleUnauthorized()
  }
  if (res.statusCode !== 200) {
    throw new Error(tt('api.httpError', { status: res.statusCode }))
  }

  const body = res.data as APIResponse<T>
  if (typeof body?.code !== 'number') {
    // 200 但拿到的不是信封：反代或别的中间层写了一段 HTML
    throw new Error(tt('api.unknown'))
  }

  // 第二层：body.code。后端已经把 msg 翻成当前语言，原样弹给用户——
  // 前端不认识也不该认识具体错误码，后端加码不用这里跟着改。
  if (body.code !== 200) {
    throw new Error(body.msg || tt('api.unknown'))
  }
  return body.data
}

/** 发一个 GET 并拆掉信封。非信封响应（pprof）见 diagnostics.ts。 */
export async function request<T>(url: string): Promise<T> {
  const res = await uni.request({
    url: BASE_URL + url,
    method: 'GET',
    header: { ...getAuthHeader(), ...getLangHeader() },
  }).catch(() => null)
  return unwrapResponse<T>(res)
}

/** 发一个会改数据的请求（POST / PUT / DELETE）并拆掉信封。 */
export async function requestWithMethod<T>(
  method: 'POST' | 'PUT' | 'DELETE',
  url: string,
  data?: any,
): Promise<T> {
  const res = await uni.request({
    url: BASE_URL + url,
    method,
    header: { 'Content-Type': 'application/json', ...getAuthHeader(), ...getLangHeader() },
    data: data === undefined ? undefined : data,
  }).catch(() => null)
  return unwrapResponse<T>(res)
}

export interface GroupsData {
  groups: GroupInfo[]
  accounts: AccountInfo[]
  bot_info: BotStatus
}

export interface WorkspacesData {
  workspaces: WorkspaceInfo[]
  bot_info: BotStatus
  /** 带 ?with_groups=1 时才有：账号 id → 该账号的会话列表 */
  groups_by_workspace?: Record<string, GroupInfo[]>
}

export interface WorkspaceGroupsData {
  workspace: WorkspaceInfo
  groups: GroupInfo[]
  accounts: AccountInfo[]
  bot_info: BotStatus
}

/** 所有账号的会话平铺（「全部会话」视图） */
export interface SessionsData {
  sessions: GroupInfo[]
  bot_info: BotStatus
}

/** 最近的报警；total 是全库总条数，可能大于 alerts.length */
export interface AlertsData {
  alerts: AlertItem[]
  total: number
}

export interface MessagesData {
  group_id: string
  group_name: string
  /** 会话类型：group = 群聊，private = 私聊（来自 groups.type） */
  type: string
  workspace_id: string
  workspace_name: string
  self_id: string
  account_name: string
  /** 已收录成员数（说过话或被 @ 过的人），和群列表同一个来源 */
  member_count: number
  /** 最近一批消息（后端封顶 500 条，时间升序） */
  messages: Message[]
  /** 库里这个群的消息总条数；messages 只给最近一部分 */
  total: number
  empty: boolean
}

export interface LoginResult {
  token?: string
}

export function fetchStatus(): Promise<BotStatus> {
  return request<BotStatus>('/status')
}

export function fetchGroups(): Promise<GroupsData> {
  return request<GroupsData>('/groups')
}

export function fetchMessages(groupId: string): Promise<MessagesData> {
  return request<MessagesData>(`/groups/${groupId}`)
}

// withGroups 为 true 时把每个账号的会话列表一并拉回来（groups_by_workspace）。
// 面板要同时显示账号汇总和账号下的群，带上它只需 1 个请求、每个账号查 1 次库。
export function fetchWorkspaces(withGroups = false): Promise<WorkspacesData> {
  return request<WorkspacesData>(withGroups ? '/workspaces?with_groups=1' : '/workspaces')
}

export function fetchWorkspaceGroups(workspaceId: string): Promise<WorkspaceGroupsData> {
  return request<WorkspaceGroupsData>(`/workspaces/${encodeURIComponent(workspaceId)}/groups`)
}

export function fetchSessions(): Promise<SessionsData> {
  return request<SessionsData>('/sessions')
}

export function fetchAlerts(limit = 50): Promise<AlertsData> {
  return request<AlertsData>(`/alerts?limit=${limit}`)
}

export function fetchWorkspaceMessages(workspaceId: string, groupId: string): Promise<MessagesData> {
  return request<MessagesData>(
    `/workspaces/${encodeURIComponent(workspaceId)}/groups/${encodeURIComponent(groupId)}`,
  )
}

export async function login(username: string, password: string): Promise<LoginResult> {
  const res = await uni.request({
    url: BASE_URL + '/login',
    method: 'POST',
    header: { 'Content-Type': 'application/json', ...getLangHeader() },
    data: { username, password },
  }).catch(() => null)
  if (!res) {
    throw new Error(tt('api.network'))
  }

  // 登录失败走的是业务码（密码错是 200 + 40101，不是 HTTP 401——
  // 那个专门留给“登录态失效”），所以这里看 body 而不是状态码。
  const body = res.data as APIResponse<LoginResult>
  if (body?.code !== 200) {
    throw new Error(body?.msg || tt('login.failed'))
  }
  return body.data
}

export async function logout() {
  await uni.request({
    url: BASE_URL + '/logout',
    method: 'POST',
    header: { ...getAuthHeader(), ...getLangHeader() },
  })
}


// ===================== super agent 管理端：群配置 / 账号配置 / 项目 =====================

export interface GroupSettingsData {
  settings: GroupSettingView[]
}

export interface WorkspaceSettingsData {
  settings: WorkspaceSettingView[]
}

export interface ProjectsData {
  projects: ProjectView[]
}

export interface GroupSettingsPatch {
  chat_enabled?: boolean
  task_enabled?: boolean
  command_admins?: string[]
}

export interface GroupMembersData {
  members: GroupMemberView[]
}

export interface MapGroupRequest {
  workspace_id: string
  group_id: string
  /** 不传 = 保留旧名单；传 [] = 清空；传 ["*"] = 所有人 */
  dispatch_admins?: string[]
}

export function fetchGroupSettings(workspaceId: string): Promise<GroupSettingsData> {
  return request<GroupSettingsData>(`/group-settings?workspace_id=${encodeURIComponent(workspaceId)}`)
}

/** 某个群在 members 表里已收录的成员（管理指令管理员下拉选项） */
export function fetchGroupMembers(workspaceId: string, groupId: string): Promise<GroupMembersData> {
  return request<GroupMembersData>(
    `/group-settings/${encodeURIComponent(workspaceId)}/${encodeURIComponent(groupId)}/members`,
  )
}

export function updateGroupSettings(
  workspaceId: string,
  groupId: string,
  patch: GroupSettingsPatch,
): Promise<{ setting: GroupSettingView }> {
  return requestWithMethod<{ setting: GroupSettingView }>(
    'PUT',
    `/group-settings/${encodeURIComponent(workspaceId)}/${encodeURIComponent(groupId)}`,
    patch,
  )
}

export function fetchWorkspaceSettings(): Promise<WorkspaceSettingsData> {
  return request<WorkspaceSettingsData>('/workspace-settings')
}

export function updateWorkspaceSettings(
  workspaceId: string,
  recordOnly: boolean,
): Promise<{ setting: WorkspaceSettingView }> {
  return requestWithMethod<{ setting: WorkspaceSettingView }>(
    'PUT',
    `/workspace-settings/${encodeURIComponent(workspaceId)}`,
    { record_only: recordOnly },
  )
}

export async function fetchProjects(includeArchived = false): Promise<ProjectView[]> {
  const data = await request<ProjectsData>(includeArchived ? '/projects?include_archived=1' : '/projects')
  return data.projects || []
}

export interface ProjectDetailData {
  project: ProjectView
  groups: ProjectGroupView[]
}

export function fetchProject(projectId: string): Promise<ProjectDetailData> {
  return request<ProjectDetailData>(`/projects/${encodeURIComponent(projectId)}`)
}

export function createProject(req: ProjectRequest): Promise<{ project: ProjectView }> {
  return requestWithMethod<{ project: ProjectView }>('POST', '/projects', req)
}

export function updateProject(projectId: string, req: ProjectRequest): Promise<{ project: ProjectView }> {
  return requestWithMethod<{ project: ProjectView }>(
    'PUT',
    `/projects/${encodeURIComponent(projectId)}`,
    req,
  )
}

export function testObjectStorage(
  storage: ObjectStorageConfig,
  projectId?: string,
): Promise<ObjectStorageTestResult> {
  return requestWithMethod<ObjectStorageTestResult>('POST', '/object-storage/test', {
    storage,
    project_id: projectId || '',
  })
}

/** 查询项目最近的 git 代理访问审计（内存环形缓冲，最多 500 条） */
export function fetchGitProxyAudits(projectId: string, limit = 50): Promise<{ items: GitProxyAudit[] }> {
  const qs = new URLSearchParams()
  if (projectId) qs.set('project_id', projectId)
  qs.set('limit', String(limit))
  return request<{ items: GitProxyAudit[] }>(`/gitproxy/audits?${qs.toString()}`)
}

export function archiveProject(projectId: string): Promise<{ project: ProjectView }> {
  return requestWithMethod<{ project: ProjectView }>(
    'POST',
    `/projects/${encodeURIComponent(projectId)}/archive`,
  )
}

export function deleteProject(projectId: string): Promise<{ ok: boolean }> {
  return requestWithMethod<{ ok: boolean }>('DELETE', `/projects/${encodeURIComponent(projectId)}`)
}

export function mapProjectGroup(
  projectId: string,
  body: MapGroupRequest,
): Promise<{ group: ProjectGroupView }> {
  return requestWithMethod<{ group: ProjectGroupView }>(
    'POST',
    `/projects/${encodeURIComponent(projectId)}/groups`,
    body,
  )
}

export function unmapProjectGroup(
  projectId: string,
  workspaceId: string,
  groupId: string,
): Promise<{ ok: boolean }> {
  return requestWithMethod<{ ok: boolean }>(
    'DELETE',
    `/projects/${encodeURIComponent(projectId)}/groups/${encodeURIComponent(workspaceId)}/${encodeURIComponent(groupId)}`,
  )
}
