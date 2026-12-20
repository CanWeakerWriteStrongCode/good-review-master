import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import {
  archiveProject,
  createProject,
  deleteProject,
  fetchGroupSettings,
  fetchProject,
  fetchProjects,
  fetchWorkspaceSettings,
  fetchWorkspaces,
  mapProjectGroup,
  unmapProjectGroup,
  updateGroupSettings,
  updateProject,
  updateWorkspaceSettings,
} from '@/api'
import type { GroupSettingsPatch, MapGroupRequest } from '@/api'
import type {
  GroupInfo,
  GroupSettingView,
  ProjectGroupView,
  ProjectRequest,
  ProjectView,
  WorkspaceInfo,
  WorkspaceSettingView,
} from '@/api/types'

/**
 * 「机器人与群」「项目」两个配置页共用的 store。
 *
 * 数据来源：
 * - workspaces / groupsByWorkspace：/api/workspaces?with_groups=1，账号汇总 + 群名兜底；
 * - groupSettingsByWs：每个账号下的群配置（state.db 的 group_settings 为唯一事实源）；
 * - workspaceSettings：账号级 record_only；
 * - projects / projectGroups：项目档案与每个项目的群映射（详情接口返回，归档项目也能看到历史映射）。
 */
export const useSuperAgentStore = defineStore('superAgent', () => {
  const workspaces = ref<WorkspaceInfo[]>([])
  const groupsByWorkspace = ref<Record<string, GroupInfo[]>>({})
  const selectedWorkspaceId = ref('')
  const groupSettingsByWs = ref<Record<string, GroupSettingView[]>>({})
  const workspaceSettings = ref<WorkspaceSettingView[]>([])
  const projects = ref<ProjectView[]>([])
  const projectGroups = ref<Record<string, ProjectGroupView[]>>({})
  const loadingGroups = ref(false)
  const loadingProjects = ref(false)

  const selectedWorkspace = computed<WorkspaceInfo | null>(
    () => workspaces.value.find((w) => w.id === selectedWorkspaceId.value) || null,
  )
  const selectedGroupSettings = computed<GroupSettingView[]>(
    () => groupSettingsByWs.value[selectedWorkspaceId.value] || [],
  )
  const selectedWorkspaceSetting = computed<WorkspaceSettingView | null>(
    () => workspaceSettings.value.find((s) => s.workspace_id === selectedWorkspaceId.value) || null,
  )

  // 全局面板顶部的汇总数字：所有账号下的群、已开启普通聊天的群、已关联项目的群。
  const totalGroupCount = computed(() => {
    let n = 0
    for (const ws of workspaces.value) {
      const rows = groupSettingsByWs.value[ws.id]
      n += rows ? rows.length : ws.group_count || 0
    }
    return n
  })
  const totalChatEnabled = computed(() => {
    let n = 0
    for (const ws of workspaces.value) {
      for (const row of groupSettingsByWs.value[ws.id] || []) {
        if (row.chat_enabled) n++
      }
    }
    return n
  })
  const totalMapped = computed(() => {
    let n = 0
    for (const ws of workspaces.value) {
      for (const row of groupSettingsByWs.value[ws.id] || []) {
        if (row.project_id) n++
      }
    }
    return n
  })

  // 群名优先取群配置里的（来自 state 查询），没有再用会话列表里的群名兜底。
  function groupNameOf(workspaceId: string, groupId: string): string {
    const rows = groupSettingsByWs.value[workspaceId] || []
    const row = rows.find((r) => r.group_id === groupId)
    if (row && row.group_name) return row.group_name
    const g = (groupsByWorkspace.value[workspaceId] || []).find((x) => x.group_id === groupId)
    return g?.group_name || ''
  }

  function workspaceNameOf(workspaceId: string): string {
    const ws = workspaces.value.find((w) => w.id === workspaceId)
    return ws?.name || workspaceId
  }

  function projectOf(projectId: string): ProjectView | null {
    return projects.value.find((p) => p.project_id === projectId) || null
  }

  async function loadWorkspacesWithGroups() {
    const data = await fetchWorkspaces(true)
    workspaces.value = data.workspaces || []
    groupsByWorkspace.value = data.groups_by_workspace || {}
    if (!workspaces.value.some((w) => w.id === selectedWorkspaceId.value)) {
      selectedWorkspaceId.value = workspaces.value[0]?.id || ''
    }
  }

  async function refreshAllGroupSettings() {
    const entries = await Promise.all(
      workspaces.value.map(async (ws) => {
        const data = await fetchGroupSettings(ws.id)
        return [ws.id, data.settings || []] as const
      }),
    )
    const map: Record<string, GroupSettingView[]> = {}
    for (const [id, rows] of entries) map[id] = rows
    groupSettingsByWs.value = map
  }

  async function refreshWorkspaceSettings() {
    const data = await fetchWorkspaceSettings()
    workspaceSettings.value = data.settings || []
  }

  async function reloadProjects() {
    const list = await fetchProjects(true)
    projects.value = list
    const details = await Promise.all(
      list.map(async (p) => {
        try {
          const detail = await fetchProject(p.project_id)
          return [p.project_id, detail.groups || []] as const
        } catch (e) {
          console.error('加载项目群映射失败', e)
          return [p.project_id, [] as ProjectGroupView[]] as const
        }
      }),
    )
    const map: Record<string, ProjectGroupView[]> = {}
    for (const [id, rows] of details) map[id] = rows
    projectGroups.value = map
  }

  async function loadGroupsPage() {
    loadingGroups.value = true
    try {
      await loadWorkspacesWithGroups()
      await Promise.all([refreshAllGroupSettings(), refreshWorkspaceSettings(), reloadProjects()])
    } finally {
      loadingGroups.value = false
    }
  }

  async function loadProjectsPage() {
    loadingProjects.value = true
    try {
      await loadWorkspacesWithGroups()
      await Promise.all([refreshAllGroupSettings(), refreshWorkspaceSettings(), reloadProjects()])
    } finally {
      loadingProjects.value = false
    }
  }

  async function selectWorkspace(id: string) {
    if (id === selectedWorkspaceId.value) return
    selectedWorkspaceId.value = id
    const data = await fetchGroupSettings(id)
    groupSettingsByWs.value = { ...groupSettingsByWs.value, [id]: data.settings || [] }
  }

  async function refreshWorkspaceGroupSettings(workspaceId: string) {
    const data = await fetchGroupSettings(workspaceId)
    groupSettingsByWs.value = { ...groupSettingsByWs.value, [workspaceId]: data.settings || [] }
  }

  async function updateGroupSwitch(workspaceId: string, groupId: string, patch: GroupSettingsPatch) {
    await updateGroupSettings(workspaceId, groupId, patch)
    await refreshWorkspaceGroupSettings(workspaceId)
  }

  async function setRecordOnly(workspaceId: string, recordOnly: boolean) {
    await updateWorkspaceSettings(workspaceId, recordOnly)
    await refreshWorkspaceSettings()
  }

  async function saveProject(editingId: string | null, req: ProjectRequest) {
    if (editingId) {
      await updateProject(editingId, req)
    } else {
      await createProject(req)
    }
    await reloadProjects()
  }

  async function archiveProjectById(projectId: string) {
    await archiveProject(projectId)
    await Promise.all([reloadProjects(), refreshAllGroupSettings()])
  }

  async function removeProject(projectId: string) {
    await deleteProject(projectId)
    await Promise.all([reloadProjects(), refreshAllGroupSettings()])
  }

  async function mapGroup(
    projectId: string,
    workspaceId: string,
    groupId: string,
    dispatchAdmins: string[] | undefined,
  ) {
    const body: MapGroupRequest = { workspace_id: workspaceId, group_id: groupId }
    if (dispatchAdmins !== undefined) body.dispatch_admins = dispatchAdmins
    await mapProjectGroup(projectId, body)
    await Promise.all([reloadProjects(), refreshAllGroupSettings()])
  }

  async function unmapGroup(projectId: string, workspaceId: string, groupId: string) {
    await unmapProjectGroup(projectId, workspaceId, groupId)
    await Promise.all([reloadProjects(), refreshAllGroupSettings()])
  }

  return {
    workspaces,
    groupsByWorkspace,
    selectedWorkspaceId,
    groupSettingsByWs,
    workspaceSettings,
    projects,
    projectGroups,
    loadingGroups,
    loadingProjects,
    selectedWorkspace,
    selectedGroupSettings,
    selectedWorkspaceSetting,
    totalGroupCount,
    totalChatEnabled,
    totalMapped,
    groupNameOf,
    workspaceNameOf,
    projectOf,
    loadGroupsPage,
    loadProjectsPage,
    selectWorkspace,
    updateGroupSwitch,
    setRecordOnly,
    saveProject,
    archiveProjectById,
    removeProject,
    mapGroup,
    unmapGroup,
  }
})
