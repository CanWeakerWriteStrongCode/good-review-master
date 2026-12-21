<template>
  <view class="page">
    <AppHeader :title="t('nav.groupSettings')" />

    <view class="page-head">
      <text class="page-title">{{ t('nav.groupSettings') }}</text>
      <text class="page-subtitle">{{ t('groupSettings.subtitle') }}</text>
    </view>

    <view class="stat-pills">
      <view class="stat-pill">
        <view class="dot"></view>
        <text>{{ t('groupSettings.summary.accounts', { count: store.workspaces.length }) }}</text>
      </view>
      <view class="stat-pill">
        <view class="dot dot-green"></view>
        <text>{{ t('groupSettings.summary.groups', { count: store.totalGroupCount }) }}</text>
      </view>
      <view class="stat-pill">
        <view class="dot dot-purple"></view>
        <text>{{ t('groupSettings.summary.mapped', { count: store.totalMapped }) }}</text>
      </view>
    </view>

    <!-- 机器人账号切换 -->
    <scroll-view class="ws-tabs" scroll-x v-if="store.workspaces.length > 0">
      <view
        class="ws-tab"
        v-for="ws in store.workspaces"
        :key="ws.id"
        :class="{ active: ws.id === store.selectedWorkspaceId }"
        @click="selectWorkspace(ws.id)"
      >
        <text class="ws-check" v-if="ws.id === store.selectedWorkspaceId">✓</text>
        <text class="ws-name">{{ ws.name || ws.id }}</text>
        <text class="ws-id">{{ ws.id }}</text>
        <text class="ws-meta">{{ t('groupSettings.workspace.meta', { groups: groupCountOf(ws.id), chat: chatCountOf(ws.id) }) }}</text>
      </view>
    </scroll-view>

    <!-- 账号级配置：只记录不回复 -->
    <view class="card account-bar" v-if="store.selectedWorkspace">
      <view class="account-info">
        <text class="account-title">{{ t('groupSettings.account.title', { name: store.selectedWorkspace.name || store.selectedWorkspace.id }) }}</text>
        <text class="account-desc">{{ t('groupSettings.account.desc') }}</text>
      </view>
      <view class="account-switch">
        <text class="switch-label">{{ t('groupSettings.account.recordOnly') }}</text>
        <view class="switch" :class="{ on: recordOnlyOn, busy: recordPending }" @click="toggleRecordOnly">
          <view class="knob"></view>
        </view>
      </view>
    </view>

    <!-- 群列表 -->
    <view class="group-list" v-if="store.selectedGroupSettings.length > 0">
      <view
        class="card group-card"
        v-for="row in store.selectedGroupSettings"
        :key="row.workspace_id + '|' + row.group_id"
        :class="{ 'is-off': !row.chat_enabled && !row.task_enabled }"
      >
        <view class="group-head">
          <view class="group-title-wrap">
            <view class="group-name-row">
              <text class="group-name">{{ groupTitle(row) }}</text>
              <text class="badge" :class="stateClass(row)">{{ stateLabel(row) }}</text>
            </view>
            <text class="group-id">{{ row.group_id }}</text>
          </view>
          <text class="sync-hint">{{ t('groupSettings.group.syncHint') }}</text>
        </view>

        <view class="switch-row">
          <view class="switch-cell">
            <view class="switch-text">
              <text class="switch-title">{{ t('groupSettings.group.chatLabel') }}<text class="switch-code">chat_enabled</text></text>
              <text class="switch-hint">{{ t('groupSettings.group.chatHint') }}</text>
            </view>
            <view class="switch" :class="{ on: row.chat_enabled }" @click="toggleChat(row)">
              <view class="knob"></view>
            </view>
          </view>
          <view class="switch-cell">
            <view class="switch-text">
              <text class="switch-title">{{ t('groupSettings.group.taskLabel') }}<text class="switch-code">task_enabled</text></text>
              <text class="switch-hint">{{ t('groupSettings.group.taskHint') }}</text>
            </view>
            <view class="switch" :class="{ on: row.task_enabled }" @click="toggleTask(row)">
              <view class="knob"></view>
            </view>
          </view>
        </view>

        <view class="meta-grid">
          <view class="meta-block">
            <text class="meta-k">{{ t('groupSettings.group.admins') }}</text>
            <view class="meta-v">
              <template v-if="row.command_admins.includes('*')">
                <text class="chip">{{ t('groupSettings.group.everyone') }} *</text>
              </template>
              <template v-else-if="row.command_admins.length > 0">
                <text class="chip" v-for="a in row.command_admins" :key="a">{{ adminLabel(row, a) }}</text>
              </template>
              <text class="faint small" v-else>{{ t('groupSettings.group.noAdmins') }}</text>
            </view>
          </view>

          <view class="meta-block">
            <text class="meta-k">{{ t('groupSettings.group.project') }}</text>
            <view class="meta-v">
              <template v-if="row.project_id">
                <text class="badge badge-purple">{{ projectName(row.project_id) }}</text>
                <text class="faint small mono">{{ row.project_id }}</text>
              </template>
              <text class="faint small" v-else>{{ t('groupSettings.group.noProject') }}</text>
            </view>
          </view>

          <view class="meta-block">
            <text class="meta-k">{{ t('groupSettings.group.dispatchAdmins') }}</text>
            <view class="meta-v">
              <template v-if="row.project_id">
                <template v-if="row.dispatch_admins.includes('*')">
                  <text class="chip">{{ t('groupSettings.group.everyone') }} *</text>
                </template>
                <template v-else-if="row.dispatch_admins.length > 0">
                  <text class="chip" v-for="a in row.dispatch_admins" :key="a">{{ dispatchAdminLabel(row, a) }}</text>
                </template>
                <text class="faint small" v-else>{{ t('groupSettings.group.unrestrained') }}</text>
              </template>
              <text class="faint small" v-else>{{ t('groupSettings.group.noDispatch') }}</text>
            </view>
          </view>

          <view class="meta-block">
            <text class="meta-k">{{ t('groupSettings.group.session') }}</text>
            <view class="meta-v">
              <text class="chip mono" v-if="row.harness_session_id">{{ row.harness_session_id }}</text>
              <text class="faint small" v-else>{{ t('groupSettings.group.sessionEmpty') }}</text>
            </view>
          </view>
        </view>

        <view class="group-actions">
          <view class="btn small" @click="openAdminsModal(row)">
            <text>{{ t('groupSettings.group.editAdmins') }}</text>
          </view>
          <view class="btn small" @click="openMapModal(row)">
            <text>{{ row.project_id ? t('groupSettings.group.changeProject') : t('groupSettings.group.mapProject') }}</text>
          </view>
          <view class="btn small ghost" v-if="row.project_id" @click="unmapRow(row)">
            <text>{{ t('groupSettings.group.unmap') }}</text>
          </view>
        </view>
      </view>
    </view>

    <view class="empty card" v-else-if="!store.loadingGroups">
      <text>{{ t('groupSettings.group.empty') }}</text>
    </view>

    <view class="loading" v-if="store.loadingGroups">
      <text>{{ t('common.loading') }}</text>
    </view>

    <!-- 管理指令管理员弹窗 -->
    <view v-if="adminModalOpen" class="modal-mask" @click="closeAdminsModal">
      <view class="modal" @click.stop>
        <view class="modal-head">
          <text class="modal-title">{{ t('groupSettings.adminsModal.title') }}</text>
          <text class="close" @click="closeAdminsModal">×</text>
        </view>
        <view class="modal-body">
          <view class="modal-note">{{ adminGroupInfo }}</view>

          <view class="field">
            <text class="field-label">{{ t('groupSettings.adminsModal.who') }}</text>
            <view class="seg">
              <view class="seg-item" :class="{ active: adminMode === 'all' }" @click="setAdminMode('all')">
                <text>{{ t('groupSettings.adminsModal.all') }}</text>
              </view>
              <view class="seg-item" :class="{ active: adminMode === 'some' }" @click="setAdminMode('some')">
                <text>{{ t('groupSettings.adminsModal.some') }}</text>
              </view>
            </view>
          </view>

          <view class="field" v-if="adminMode === 'some'">
            <text class="field-label">{{ t('groupSettings.adminsModal.memberLabel') }}</text>
            <view class="multi-select" :class="{ open: adminDropdownOpen }">
              <view class="multi-trigger" @click="toggleAdminDropdown">
                <text class="multi-value" v-if="adminMembers.length > 0">
                  {{ t('groupSettings.adminsModal.selectedCount', { count: adminMembers.length }) }}
                </text>
                <text class="multi-placeholder" v-else>{{ t('groupSettings.adminsModal.selectPlaceholder') }}</text>
                <text class="multi-arrow">{{ adminDropdownOpen ? '▴' : '▾' }}</text>
              </view>
              <view class="multi-panel" v-if="adminDropdownOpen">
                <view class="multi-search">
                  <input
                    class="input"
                    v-model="adminSearch"
                    :placeholder="t('groupSettings.adminsModal.searchPlaceholder')"
                  />
                </view>
                <scroll-view scroll-y class="multi-list">
                  <view v-if="adminMembersLoading" class="multi-empty">
                    <text>{{ t('common.loading') }}</text>
                  </view>
                  <view v-else-if="filteredAdminOptions.length === 0" class="multi-empty">
                    <text>{{ adminSearch.trim() ? t('groupSettings.adminsModal.noMatch') : t('groupSettings.adminsModal.noDbMembers') }}</text>
                  </view>
                  <template v-else>
                    <view
                      class="multi-option"
                      v-for="m in filteredAdminOptions"
                      :key="m.user_id"
                      :class="{ selected: adminMembers.includes(m.user_id) }"
                      @click="toggleAdminMember(m.user_id)"
                    >
                      <view class="multi-option-main">
                        <view class="multi-option-name-row">
                          <text class="multi-option-name">{{ m.name }}</text>
                          <text class="multi-option-tag" v-if="m.notInTable">{{ t('groupSettings.adminsModal.notInMembers') }}</text>
                        </view>
                        <text class="multi-option-id">{{ m.user_id }}</text>
                      </view>
                      <text class="multi-check">{{ adminMembers.includes(m.user_id) ? '✓' : '' }}</text>
                    </view>
                  </template>
                </scroll-view>
              </view>
            </view>
            <text class="field-help">{{ t('groupSettings.adminsModal.help') }}</text>
            <view class="chips" style="margin-top: 8px">
              <template v-if="adminMembers.length > 0">
                <text class="chip" v-for="a in adminMembers" :key="a">
                  {{ adminMemberName(a) }}<text class="chip-x" @click="removeAdminMember(a)">×</text>
                </text>
              </template>
              <text class="faint small" v-else>{{ t('groupSettings.adminsModal.noMembers') }}</text>
            </view>
          </view>
          <view class="modal-note" v-else>
            <text>{{ t('groupSettings.adminsModal.allChip') }}</text>
          </view>

          <view class="field">
            <text class="field-help">{{ t('groupSettings.adminsModal.tip') }}</text>
          </view>
        </view>
        <view class="modal-foot">
          <view class="btn" @click="closeAdminsModal"><text>{{ t('common.cancel') }}</text></view>
          <view class="btn primary" :class="{ disabled: adminSaving }" @click="saveAdmins">
            <text>{{ t('common.save') }}</text>
          </view>
        </view>
      </view>
    </view>

    <!-- 关联项目 / 派活管理员弹窗 -->
    <GroupMapModal
      :visible="mapModalOpen"
      mode="group"
      :workspace-id="mapWsId"
      :group-id="mapGid"
      @close="mapModalOpen = false"
    />

    <TabBar current="groupSettings" />
  </view>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { onLoad } from '@dcloudio/uni-app'
import { fetchGroupMembers } from '@/api'
import { useSuperAgentStore } from '@/stores/superAgent'
import { useAuthStore } from '@/stores/auth'
import { useLocale } from '@/composables/useLocale'
import type { GroupMemberView, GroupSettingView } from '@/api/types'
import AppHeader from '@/components/AppHeader.vue'
import TabBar from '@/components/TabBar.vue'
import GroupMapModal from '@/components/GroupMapModal.vue'

interface AdminOption {
  user_id: string
  name: string
  /** 旧配置里保留下来、但 members 表查不到的人 */
  notInTable?: boolean
}

const store = useSuperAgentStore()
const authStore = useAuthStore()
const { t } = useLocale()

const recordPending = ref(false)
const mapModalOpen = ref(false)
const mapWsId = ref('')
const mapGid = ref('')

const adminModalOpen = ref(false)
const adminTarget = ref<{ wsId: string; groupId: string } | null>(null)
const adminMode = ref<'all' | 'some'>('all')
const adminMembers = ref<string[]>([])
const adminDropdownOpen = ref(false)
const adminSearch = ref('')
const adminDbMembers = ref<GroupMemberView[]>([])
const adminMembersLoading = ref(false)
const adminSaving = ref(false)

const adminOptions = computed<AdminOption[]>(() => {
  const list: AdminOption[] = adminDbMembers.value.map((m) => ({
    user_id: m.user_id,
    name: m.name || m.user_id,
  }))
  const seen = new Set(list.map((m) => m.user_id))
  for (const id of adminMembers.value) {
    if (!seen.has(id)) {
      list.push({ user_id: id, name: id, notInTable: true })
      seen.add(id)
    }
  }
  return list
})

const filteredAdminOptions = computed(() => {
  const q = adminSearch.value.trim().toLowerCase()
  if (!q) return adminOptions.value
  return adminOptions.value.filter(
    (m) => m.name.toLowerCase().includes(q) || m.user_id.toLowerCase().includes(q),
  )
})

const recordOnlyOn = computed(() => !!store.selectedWorkspaceSetting?.record_only)

const adminGroupInfo = computed(() => {
  if (!adminTarget.value) return ''
  const { wsId, groupId } = adminTarget.value
  return t('groupSettings.adminsModal.groupInfo', {
    group: store.groupNameOf(wsId, groupId) || t('groupSettings.group.unnamed'),
    workspace: store.workspaceNameOf(wsId),
  })
})

function notify(message: string) {
  uni.showToast({ title: message, icon: 'none', duration: 2200 })
}

onLoad((query) => {
  const ws = (query as Record<string, string> | undefined)?.ws
  if (ws) store.selectedWorkspaceId = ws
})

onMounted(async () => {
  if (!authStore.isAuthenticated()) {
    uni.reLaunch({ url: '/pages/login/index' })
    return
  }
  try {
    await store.loadGroupsPage()
  } catch (e: any) {
    notify(e?.message || t('common.unknown'))
  }
})

function groupCountOf(workspaceId: string): number {
  const rows = store.groupSettingsByWs[workspaceId]
  if (rows) return rows.length
  const ws = store.workspaces.find((w) => w.id === workspaceId)
  return ws?.group_count || 0
}

function chatCountOf(workspaceId: string): number {
  return (store.groupSettingsByWs[workspaceId] || []).filter((r) => r.chat_enabled).length
}

async function selectWorkspace(id: string) {
  try {
    await store.selectWorkspace(id)
  } catch (e: any) {
    notify(e?.message || t('common.unknown'))
  }
}

function groupTitle(row: GroupSettingView): string {
  return store.groupNameOf(row.workspace_id, row.group_id) || t('groupSettings.group.unnamed')
}

function projectName(projectId: string): string {
  return store.projectOf(projectId)?.name || projectId
}

function adminLabel(row: GroupSettingView, userId: string): string {
  return row.command_admin_names?.[userId] || userId
}

function dispatchAdminLabel(row: GroupSettingView, userId: string): string {
  return row.dispatch_admin_names?.[userId] || userId
}

function adminMemberName(userId: string): string {
  const found = adminOptions.value.find((m) => m.user_id === userId)
  return found?.name || userId
}

function stateLabel(row: GroupSettingView): string {
  if (row.chat_enabled) return t('groupSettings.group.stateNormal')
  if (row.task_enabled) return t('groupSettings.group.stateTaskOnly')
  return t('groupSettings.group.stateArchiveOnly')
}

function stateClass(row: GroupSettingView): string {
  if (row.chat_enabled) return 'badge-green'
  if (row.task_enabled) return 'badge-amber'
  return 'badge-gray'
}

async function toggleRecordOnly() {
  const ws = store.selectedWorkspace
  if (!ws || recordPending.value) return
  const next = !recordOnlyOn.value
  const name = ws.name || ws.id
  recordPending.value = true
  try {
    await store.setRecordOnly(ws.id, next)
    if (next) notify(t('groupSettings.toast.recordOn', { name }))
    else notify(t('groupSettings.toast.recordOff', { name }))
  } catch (e: any) {
    notify(e?.message || t('common.unknown'))
  } finally {
    recordPending.value = false
  }
}

async function toggleChat(row: GroupSettingView) {
  const next = !row.chat_enabled
  const name = groupTitle(row)
  try {
    await store.updateGroupSwitch(row.workspace_id, row.group_id, { chat_enabled: next })
    if (next) notify(t('groupSettings.toast.chatOn', { name }))
    else notify(t('groupSettings.toast.chatOff', { name }))
  } catch (e: any) {
    notify(e?.message || t('common.unknown'))
  }
}

async function toggleTask(row: GroupSettingView) {
  const next = !row.task_enabled
  const name = groupTitle(row)
  try {
    await store.updateGroupSwitch(row.workspace_id, row.group_id, { task_enabled: next })
    if (next) notify(t('groupSettings.toast.taskOn', { name }))
    else notify(t('groupSettings.toast.taskOff', { name }))
  } catch (e: any) {
    notify(e?.message || t('common.unknown'))
  }
}

async function unmapRow(row: GroupSettingView) {
  if (!row.project_id) return
  const name = groupTitle(row)
  try {
    await store.unmapGroup(row.project_id, row.workspace_id, row.group_id)
    notify(t('groupSettings.toast.unmapped', { name }))
  } catch (e: any) {
    notify(e?.message || t('common.unknown'))
  }
}

function openMapModal(row: GroupSettingView) {
  mapWsId.value = row.workspace_id
  mapGid.value = row.group_id
  mapModalOpen.value = true
}

function openAdminsModal(row: GroupSettingView) {
  adminTarget.value = { wsId: row.workspace_id, groupId: row.group_id }
  adminMode.value = row.command_admins.includes('*') ? 'all' : 'some'
  adminMembers.value = row.command_admins.filter((a) => a !== '*')
  adminDropdownOpen.value = false
  adminSearch.value = ''
  adminDbMembers.value = []
  adminMembersLoading.value = true
  adminModalOpen.value = true
  void loadAdminMembers(row.workspace_id, row.group_id)
}

async function loadAdminMembers(wsId: string, groupId: string) {
  try {
    const data = await fetchGroupMembers(wsId, groupId)
    if (adminTarget.value?.wsId === wsId && adminTarget.value?.groupId === groupId) {
      adminDbMembers.value = data.members || []
    }
  } catch (e: any) {
    notify(e?.message || t('common.unknown'))
  } finally {
    if (adminTarget.value?.wsId === wsId && adminTarget.value?.groupId === groupId) {
      adminMembersLoading.value = false
    }
  }
}

function closeAdminsModal() {
  adminModalOpen.value = false
  adminDropdownOpen.value = false
}

function toggleAdminDropdown() {
  adminDropdownOpen.value = !adminDropdownOpen.value
}

function setAdminMode(mode: 'all' | 'some') {
  adminMode.value = mode
  adminDropdownOpen.value = false
}

function toggleAdminMember(userId: string) {
  if (adminMembers.value.includes(userId)) {
    adminMembers.value = adminMembers.value.filter((x) => x !== userId)
  } else {
    adminMembers.value = [...adminMembers.value, userId]
  }
}

function removeAdminMember(value: string) {
  adminMembers.value = adminMembers.value.filter((x) => x !== value)
}

async function saveAdmins() {
  if (!adminTarget.value || adminSaving.value) return
  const admins = adminMode.value === 'all'
    ? ['*']
    : adminMembers.value.filter((x) => x !== '*').map((x) => x.trim()).filter(Boolean)
  if (admins.length === 0) {
    notify(t('groupSettings.adminsModal.needMember'))
    return
  }
  const { wsId, groupId } = adminTarget.value
  adminSaving.value = true
  try {
    await store.updateGroupSwitch(wsId, groupId, { command_admins: admins })
    adminModalOpen.value = false
    notify(t('groupSettings.toast.adminsSaved'))
  } catch (e: any) {
    notify(e?.message || t('common.unknown'))
  } finally {
    adminSaving.value = false
  }
}
</script>

<style scoped>
.page {
  min-height: 100vh;
  padding: 12px;
  padding-bottom: calc(86px + env(safe-area-inset-bottom));
  box-sizing: border-box;
}
.page-head {
  margin-bottom: 12px;
}
.page-title {
  display: block;
  font-size: 19px;
  font-weight: 700;
  color: #1d3557;
  letter-spacing: 0.2px;
}
.page-subtitle {
  display: block;
  font-size: 12.5px;
  color: #6b7280;
  margin-top: 4px;
  line-height: 1.6;
}
.stat-pills {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin-bottom: 12px;
}
.stat-pill {
  display: flex;
  align-items: center;
  gap: 6px;
  background: #fff;
  border: 1px solid #e3e6ec;
  border-radius: 999px;
  padding: 5px 12px;
  font-size: 12px;
  color: #556;
  box-shadow: 0 1px 3px rgba(16, 24, 40, 0.06);
}
.dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: #4a9fd4;
}
.dot-green {
  background: #15803d;
}
.dot-purple {
  background: #6d28d9;
}
.ws-tabs {
  display: flex;
  gap: 10px;
  margin-bottom: 12px;
  white-space: nowrap;
  width: 100%;
}
.ws-tab {
  position: relative;
  display: inline-flex;
  flex-direction: column;
  min-width: 220px;
  background: #fff;
  border: 1px solid #e3e6ec;
  border-radius: 12px;
  padding: 10px 14px;
  box-shadow: 0 1px 3px rgba(16, 24, 40, 0.06);
  box-sizing: border-box;
  vertical-align: top;
}
.ws-tab + .ws-tab {
  margin-left: 10px;
}
.ws-tab.active {
  border-color: #4a9fd4;
  box-shadow: 0 0 0 2px rgba(74, 159, 212, 0.15);
}
.ws-check {
  position: absolute;
  top: 8px;
  right: 10px;
  color: #4a9fd4;
  font-size: 14px;
  font-weight: 700;
}
.ws-name {
  font-size: 13.5px;
  font-weight: 600;
  color: #1d3557;
  white-space: normal;
  padding-right: 18px;
}
.ws-id {
  font-size: 11px;
  color: #9aa3af;
  margin-top: 3px;
  word-break: break-all;
  white-space: normal;
}
.ws-meta {
  font-size: 11.5px;
  color: #6b7280;
  margin-top: 5px;
}
.card {
  background: #fff;
  border: 1px solid #e3e6ec;
  border-radius: 14px;
  box-shadow: 0 1px 3px rgba(16, 24, 40, 0.06);
}
.account-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 14px;
  margin-bottom: 12px;
}
.account-info {
  min-width: 0;
  flex: 1;
}
.account-title {
  display: block;
  font-size: 13px;
  font-weight: 600;
  color: #1d3557;
}
.account-desc {
  display: block;
  font-size: 12px;
  color: #6b7280;
  margin-top: 3px;
  line-height: 1.6;
}
.account-switch {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-shrink: 0;
}
.switch-label {
  font-size: 12px;
  color: #6b7280;
}
/* 自定义开关：避免 uni switch 样式不统一 */
.switch {
  position: relative;
  width: 42px;
  height: 24px;
  border-radius: 999px;
  background: #cfd5df;
  flex-shrink: 0;
  transition: background 0.16s;
}
.switch.on {
  background: #4a9fd4;
}
.switch.busy {
  opacity: 0.6;
}
.knob {
  position: absolute;
  top: 3px;
  left: 3px;
  width: 18px;
  height: 18px;
  border-radius: 50%;
  background: #fff;
  box-shadow: 0 1px 3px rgba(0, 0, 0, 0.22);
  transition: transform 0.16s;
}
.switch.on .knob {
  transform: translateX(18px);
}
.group-list {
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.group-card {
  padding: 14px 14px 12px;
}
.group-card.is-off {
  background: #fbfcfd;
}
.group-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 10px;
  margin-bottom: 10px;
}
.group-title-wrap {
  min-width: 0;
  flex: 1;
}
.group-name-row {
  display: flex;
  align-items: center;
  gap: 7px;
  flex-wrap: wrap;
}
.group-name {
  font-size: 14px;
  font-weight: 600;
  color: #1f2a3d;
  word-break: break-all;
}
.group-id {
  display: block;
  font-size: 11.5px;
  color: #9aa3af;
  margin-top: 2px;
  word-break: break-all;
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
}
.sync-hint {
  font-size: 11px;
  color: #9aa3af;
  flex-shrink: 0;
  max-width: 150px;
  text-align: right;
  line-height: 1.5;
}
.badge {
  display: inline-flex;
  align-items: center;
  border-radius: 999px;
  font-size: 11px;
  padding: 2px 8px;
  font-weight: 600;
  white-space: nowrap;
}
.badge-green {
  color: #15803d;
  background: #e8f7ee;
}
.badge-amber {
  color: #b45309;
  background: #fef3c7;
}
.badge-gray {
  color: #5b6573;
  background: #eef1f5;
}
.badge-purple {
  color: #6d28d9;
  background: #ede9fe;
}
.switch-row {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
  padding: 10px 12px;
  background: #f7f9fb;
  border: 1px solid #eef1f5;
  border-radius: 10px;
  margin-bottom: 10px;
}
.switch-cell {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 10px;
}
.switch-text {
  min-width: 0;
  flex: 1;
}
.switch-title {
  display: block;
  font-size: 12.5px;
  font-weight: 600;
  color: #334;
}
.switch-code {
  font-size: 10.5px;
  font-weight: 400;
  color: #9aa3af;
  background: #eef1f5;
  padding: 1px 5px;
  border-radius: 4px;
  margin-left: 6px;
  font-family: ui-monospace, Consolas, monospace;
}
.switch-hint {
  display: block;
  font-size: 11.5px;
  color: #6b7280;
  margin-top: 2px;
  line-height: 1.5;
}
.meta-grid {
  display: grid;
  grid-template-columns: 1.1fr 1.1fr 1fr 0.9fr;
  gap: 10px;
  padding-top: 10px;
  border-top: 1px dashed #eef1f5;
}
.meta-block {
  min-width: 0;
}
.meta-k {
  display: block;
  font-size: 11px;
  color: #9aa3af;
  margin-bottom: 4px;
  letter-spacing: 0.2px;
}
.meta-v {
  display: flex;
  align-items: center;
  gap: 5px;
  flex-wrap: wrap;
  min-height: 22px;
}
.chips {
  display: flex;
  flex-wrap: wrap;
  gap: 5px;
  align-items: center;
}
.chip {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  background: #f3f5f8;
  border: 1px solid #e2e7ee;
  border-radius: 7px;
  padding: 2px 8px;
  font-size: 12px;
  color: #334;
  word-break: break-all;
}
.chip.mono {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 11.5px;
}
.chip-x {
  color: #9aa3af;
  font-size: 13px;
  line-height: 1;
  margin-left: 2px;
}
.faint {
  color: #9aa3af;
}
.small {
  font-size: 12px;
}
.mono {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
}
.group-actions {
  display: flex;
  gap: 6px;
  flex-wrap: wrap;
  margin-top: 10px;
  padding-top: 10px;
  border-top: 1px dashed #eef1f5;
}
.btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border-radius: 9px;
  border: 1px solid #d5dbe4;
  background: #fff;
  color: #334;
  font-size: 12.5px;
  padding: 7px 12px;
  white-space: nowrap;
  box-sizing: border-box;
}
.btn.small {
  padding: 5px 9px;
  font-size: 12px;
  border-radius: 8px;
}
.btn.ghost {
  border-color: transparent;
  background: transparent;
  color: #3d8cbd;
}
.btn.primary {
  background: #4a9fd4;
  border-color: #3d8cbd;
  color: #fff;
  font-weight: 600;
}
.btn.disabled {
  opacity: 0.55;
}
.empty {
  padding: 34px 18px;
  text-align: center;
  color: #6b7280;
  font-size: 13px;
}
.loading {
  text-align: center;
  color: #6b7280;
  font-size: 13px;
  padding: 18px 0;
}
.modal-mask {
  position: fixed;
  top: 0;
  left: 0;
  right: 0;
  bottom: 0;
  z-index: 900;
  background: rgba(15, 23, 42, 0.46);
  display: flex;
  align-items: flex-start;
  justify-content: center;
  padding: 48px 14px 24px;
  overflow-y: auto;
  box-sizing: border-box;
}
.modal {
  width: 100%;
  max-width: 520px;
  background: #fff;
  border-radius: 14px;
  overflow: hidden;
  box-shadow: 0 24px 60px rgba(15, 23, 42, 0.28);
}
.modal-head {
  padding: 14px 16px 12px;
  border-bottom: 1px solid #eef1f5;
  display: flex;
  align-items: center;
  justify-content: space-between;
}
.modal-title {
  font-size: 15px;
  font-weight: 600;
  color: #1d3557;
}
.close {
  font-size: 22px;
  color: #9aa3af;
  line-height: 1;
  padding: 0 2px;
}
.modal-body {
  padding: 14px 16px;
}
.modal-note {
  background: #f7f9fb;
  border: 1px solid #eef1f5;
  border-radius: 9px;
  padding: 8px 10px;
  font-size: 12px;
  color: #6b7280;
  margin-bottom: 12px;
  line-height: 1.6;
}
.field {
  margin-bottom: 12px;
}
.field:last-child {
  margin-bottom: 0;
}
.field-label {
  display: block;
  font-size: 12px;
  font-weight: 600;
  color: #445;
  margin-bottom: 5px;
}
.field-help {
  display: block;
  font-size: 11.5px;
  color: #9aa3af;
  margin-top: 4px;
  line-height: 1.5;
}
.input {
  width: 100%;
  border: 1px solid #d5dbe4;
  border-radius: 9px;
  padding: 8px 10px;
  font-size: 13px;
  color: #222;
  background: #fff;
  box-sizing: border-box;
  height: 36px;
}
.chip-input-wrap {
  display: flex;
  gap: 6px;
  align-items: center;
}
.chip-input-wrap .input {
  flex: 1;
}
.multi-select {
  position: relative;
}
.multi-trigger {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  min-height: 36px;
  border: 1px solid #d5dbe4;
  border-radius: 9px;
  padding: 7px 10px;
  background: #fff;
  box-sizing: border-box;
}
.multi-select.open .multi-trigger {
  border-color: #4a9fd4;
  box-shadow: 0 0 0 2px rgba(74, 159, 212, 0.15);
}
.multi-value {
  font-size: 13px;
  color: #1d3557;
  font-weight: 600;
}
.multi-placeholder {
  font-size: 13px;
  color: #9aa3af;
}
.multi-arrow {
  font-size: 12px;
  color: #6b7280;
  flex-shrink: 0;
}
.multi-panel {
  margin-top: 6px;
  border: 1px solid #d5dbe4;
  border-radius: 10px;
  background: #fff;
  box-shadow: 0 8px 24px rgba(15, 23, 42, 0.12);
  overflow: hidden;
}
.multi-search {
  padding: 8px 8px 6px;
  border-bottom: 1px solid #eef1f5;
}
.multi-search .input {
  height: 32px;
  font-size: 12.5px;
}
.multi-list {
  max-height: 220px;
}
.multi-empty {
  padding: 16px 12px;
  text-align: center;
  font-size: 12px;
  color: #9aa3af;
  line-height: 1.6;
}
.multi-option {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 8px 10px;
  border-bottom: 1px solid #f3f5f8;
}
.multi-option:last-child {
  border-bottom: none;
}
.multi-option.selected {
  background: #f0f8fd;
}
.multi-option-main {
  min-width: 0;
  flex: 1;
}
.multi-option-name-row {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}
.multi-option-name {
  font-size: 13px;
  color: #1f2a3d;
  font-weight: 600;
}
.multi-option-tag {
  font-size: 10px;
  color: #b45309;
  background: #fef3c7;
  border-radius: 4px;
  padding: 1px 5px;
}
.multi-option-id {
  display: block;
  font-size: 11px;
  color: #9aa3af;
  margin-top: 2px;
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  word-break: break-all;
}
.multi-check {
  width: 18px;
  text-align: center;
  font-size: 14px;
  color: #4a9fd4;
  font-weight: 700;
  flex-shrink: 0;
}
.seg {
  display: flex;
  background: #f0f2f5;
  border-radius: 9px;
  padding: 3px;
  gap: 2px;
}
.seg-item {
  flex: 1;
  text-align: center;
  border-radius: 7px;
  padding: 6px 8px;
  font-size: 12px;
  color: #6b7280;
}
.seg-item.active {
  background: #fff;
  color: #1d3557;
  font-weight: 600;
  box-shadow: 0 1px 3px rgba(0, 0, 0, 0.08);
}
.modal-foot {
  padding: 12px 16px 14px;
  border-top: 1px solid #eef1f5;
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
}
@media (max-width: 820px) {
  .meta-grid {
    grid-template-columns: 1fr 1fr;
  }
  .switch-row {
    grid-template-columns: 1fr;
  }
  .account-bar {
    flex-direction: column;
    align-items: flex-start;
  }
  .account-switch {
    align-self: flex-end;
  }
  .sync-hint {
    display: none;
  }
}
</style>
