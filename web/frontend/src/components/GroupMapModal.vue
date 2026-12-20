<template>
  <view v-if="visible" class="modal-mask" @click="close">
    <view class="modal" @click.stop>
      <view class="modal-head">
        <text class="modal-title">{{ modalTitle }}</text>
        <text class="close" @click="close">×</text>
      </view>

      <view class="modal-body">
        <view class="modal-note" v-if="mode === 'group' && groupInfoText">{{ groupInfoText }}</view>

        <!-- 从群卡片进入：账号与群固定，只选项目 -->
        <template v-if="mode === 'project'">
          <view class="field">
            <text class="field-label">{{ t('groupSettings.mapModal.workspaceLabel') }}</text>
            <picker mode="selector" :range="workspaceLabels" :value="workspaceIndex" @change="onWorkspaceChange">
              <view class="picker-value">{{ workspaceValue || t('groupSettings.mapModal.groupPlaceholder') }}</view>
            </picker>
          </view>
          <view class="field">
            <text class="field-label">{{ t('groupSettings.mapModal.groupLabel') }}<text class="req">*</text></text>
            <picker
              mode="selector"
              :range="groupLabels"
              :value="groupIndex"
              :disabled="groupLabels.length === 0"
              @change="onGroupChange"
            >
              <view class="picker-value" :class="{ placeholder: !groupValue }">
                {{ groupValue || t('groupSettings.mapModal.groupPlaceholder') }}
              </view>
            </picker>
          </view>
        </template>

        <view class="field">
          <text class="field-label">{{ t('groupSettings.mapModal.projectLabel') }}<text class="req">*</text></text>
          <picker
            mode="selector"
            :range="projectLabels"
            :value="projectIndex"
            :disabled="mode === 'project'"
            @change="onProjectChange"
          >
            <view class="picker-value" :class="{ placeholder: !projectValue }">
              {{ projectValue || t('groupSettings.mapModal.projectPlaceholder') }}
            </view>
          </picker>
          <text class="field-help">{{ t('groupSettings.mapModal.projectHelp') }}</text>
        </view>

        <view class="field">
          <text class="field-label">{{ t('groupSettings.mapModal.dispatchLabel') }}</text>
          <view class="chip-input-wrap">
            <input
              class="input"
              v-model="dispatchInput"
              :placeholder="t('groupSettings.mapModal.dispatchPlaceholder')"
              @confirm="addDispatch"
            />
            <view class="btn" @click="addDispatch"><text>{{ t('common.add') }}</text></view>
          </view>
          <view class="chips" style="margin-top: 8px">
            <template v-if="dispatchAdmins.length > 0">
              <text class="chip mono" v-for="a in dispatchAdmins" :key="a">
                {{ a }}<text class="chip-x" @click="removeDispatch(a)">×</text>
              </text>
            </template>
            <text class="faint small" v-else>{{ t('groupSettings.mapModal.noDispatch') }}</text>
          </view>
          <text class="field-help">{{ t('groupSettings.mapModal.dispatchHelp') }}</text>
        </view>
      </view>

      <view class="modal-foot">
        <view class="btn danger foot-left" v-if="canUnmap" @click="doUnmap">
          <text>{{ t('groupSettings.group.unmap') }}</text>
        </view>
        <view class="btn" @click="close"><text>{{ t('common.cancel') }}</text></view>
        <view class="btn primary" :class="{ disabled: saving }" @click="save">
          <text>{{ t('common.save') }}</text>
        </view>
      </view>
    </view>
  </view>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useSuperAgentStore } from '@/stores/superAgent'
import { useLocale } from '@/composables/useLocale'
import type { GroupSettingView } from '@/api/types'

const props = defineProps<{
  visible: boolean
  /** group：从群卡片打开（账号、群固定）；project：从项目卡片打开（项目固定，选账号和群） */
  mode: 'group' | 'project'
  workspaceId?: string
  groupId?: string
  projectId?: string
}>()

const emit = defineEmits<{ (e: 'close'): void }>()

const store = useSuperAgentStore()
const { t } = useLocale()

const selectedWsId = ref('')
const selectedGroupId = ref('')
const selectedProjectId = ref('')
const dispatchAdmins = ref<string[]>([])
const dispatchInput = ref('')
const saving = ref(false)

const activeProjects = computed(() => store.projects.filter((p) => p.status === 'active'))
const projectLabels = computed(() =>
  activeProjects.value.map((p) => t('groupSettings.mapModal.projectOption', { name: p.name, id: p.project_id })),
)
const projectIndex = computed(() => Math.max(0, activeProjects.value.findIndex((p) => p.project_id === selectedProjectId.value)))
const projectValue = computed(() => {
  const p = activeProjects.value.find((x) => x.project_id === selectedProjectId.value)
  if (!p) return ''
  return t('groupSettings.mapModal.projectOption', { name: p.name, id: p.project_id })
})

const workspaceLabels = computed(() => store.workspaces.map((w) => w.name || w.id))
const workspaceIndex = computed(() => Math.max(0, store.workspaces.findIndex((w) => w.id === selectedWsId.value)))
const workspaceValue = computed(() => {
  const ws = store.workspaces.find((w) => w.id === selectedWsId.value)
  return ws ? ws.name || ws.id : ''
})

const groupRows = computed<GroupSettingView[]>(() => store.groupSettingsByWs[selectedWsId.value] || [])
const groupLabels = computed(() =>
  groupRows.value.map((row) => {
    const name = store.groupNameOf(row.workspace_id, row.group_id) || t('groupSettings.group.unnamed')
    return `${name} · ${shortId(row.group_id)}`
  }),
)
const groupIndex = computed(() => Math.max(0, groupRows.value.findIndex((row) => row.group_id === selectedGroupId.value)))
const groupValue = computed(() => groupLabels.value[groupIndex.value] || '')

const currentRow = computed<GroupSettingView | null>(() => {
  if (!selectedWsId.value || !selectedGroupId.value) return null
  return groupRows.value.find((row) => row.group_id === selectedGroupId.value) || null
})

const canUnmap = computed(() => !!currentRow.value?.project_id)
const groupInfoText = computed(() => {
  if (props.mode !== 'group') return ''
  const name = store.groupNameOf(selectedWsId.value, selectedGroupId.value) || t('groupSettings.group.unnamed')
  return t('groupSettings.mapModal.groupInfo', {
    group: name,
    workspace: store.workspaceNameOf(selectedWsId.value),
  })
})

const modalTitle = computed(() =>
  props.mode === 'project' || !currentRow.value?.project_id
    ? t('groupSettings.mapModal.title')
    : t('groupSettings.group.changeProject'),
)

function shortId(id: string): string {
  return id && id.length > 18 ? `${id.slice(0, 8)}…${id.slice(-6)}` : id
}

function findRow(wsId: string, gid: string): GroupSettingView | null {
  const rows = store.groupSettingsByWs[wsId] || []
  return rows.find((r) => r.group_id === gid) || null
}

function init() {
  dispatchInput.value = ''
  if (props.mode === 'group') {
    selectedWsId.value = props.workspaceId || store.selectedWorkspaceId || ''
    selectedGroupId.value = props.groupId || ''
    selectedProjectId.value = props.projectId || ''
    dispatchAdmins.value = []
    const row = findRow(selectedWsId.value, selectedGroupId.value)
    if (row) {
      selectedProjectId.value = row.project_id || ''
      dispatchAdmins.value = [...(row.dispatch_admins || [])]
    }
    return
  }
  // 从项目卡片进入：项目固定，先默认选当前账号、不选群
  selectedProjectId.value = props.projectId || ''
  selectedWsId.value = store.selectedWorkspaceId || store.workspaces[0]?.id || ''
  selectedGroupId.value = ''
  dispatchAdmins.value = []
}

watch(
  () => props.visible,
  (open) => {
    if (open) init()
  },
  { immediate: true },
)

function onProjectChange(e: any) {
  const idx = Number(e?.detail?.value ?? 0)
  selectedProjectId.value = activeProjects.value[idx]?.project_id || ''
}

function onWorkspaceChange(e: any) {
  const idx = Number(e?.detail?.value ?? 0)
  selectedWsId.value = store.workspaces[idx]?.id || ''
  selectedGroupId.value = ''
  dispatchAdmins.value = []
}

function onGroupChange(e: any) {
  const idx = Number(e?.detail?.value ?? 0)
  selectedGroupId.value = groupRows.value[idx]?.group_id || ''
  const row = currentRow.value
  // 若该群已经映射到当前项目，回填原派活管理员；否则清空
  if (row && row.project_id === selectedProjectId.value) {
    dispatchAdmins.value = [...(row.dispatch_admins || [])]
  } else {
    dispatchAdmins.value = []
  }
}

function addDispatch() {
  const v = dispatchInput.value.trim()
  if (!v) return
  if (v === '*') {
    dispatchAdmins.value = ['*']
  } else if (!dispatchAdmins.value.includes('*') && !dispatchAdmins.value.includes(v)) {
    dispatchAdmins.value = [...dispatchAdmins.value, v]
  }
  dispatchInput.value = ''
}

function removeDispatch(value: string) {
  dispatchAdmins.value = dispatchAdmins.value.filter((x) => x !== value)
}

function close() {
  emit('close')
}

function notify(message: string) {
  uni.showToast({ title: message, icon: 'none', duration: 2200 })
}

async function save() {
  if (saving.value) return
  if (!selectedProjectId.value || !selectedGroupId.value) {
    const msg = !selectedProjectId.value
      ? t('groupSettings.mapModal.pickProject')
      : t('groupSettings.mapModal.pickGroup')
    notify(msg)
    return
  }
  saving.value = true
  try {
    await store.mapGroup(
      selectedProjectId.value,
      selectedWsId.value,
      selectedGroupId.value,
      dispatchAdmins.value.slice(),
    )
    const groupName = store.groupNameOf(selectedWsId.value, selectedGroupId.value) || t('groupSettings.group.unnamed')
    const project = store.projectOf(selectedProjectId.value)
    notify(
      t('groupSettings.toast.mapped', {
        name: groupName,
        project: project?.name || selectedProjectId.value,
      }),
    )
    emit('close')
  } catch (e: any) {
    notify(e?.message || t('common.unknown'))
  } finally {
    saving.value = false
  }
}

async function doUnmap() {
  const row = currentRow.value
  if (!row || !row.project_id || saving.value) return
  saving.value = true
  try {
    await store.unmapGroup(row.project_id, selectedWsId.value, row.group_id)
    const name = store.groupNameOf(selectedWsId.value, row.group_id) || t('groupSettings.group.unnamed')
    notify(t('groupSettings.toast.unmapped', { name }))
    emit('close')
  } catch (e: any) {
    notify(e?.message || t('common.unknown'))
  } finally {
    saving.value = false
  }
}
</script>

<style scoped>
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
  gap: 10px;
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
  word-break: break-all;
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
.req {
  color: #dc2626;
  margin-left: 2px;
}
.field-help {
  display: block;
  font-size: 11.5px;
  color: #9aa3af;
  margin-top: 4px;
  line-height: 1.5;
}
.picker-value {
  border: 1px solid #d5dbe4;
  border-radius: 9px;
  padding: 9px 10px;
  font-size: 13px;
  color: #222;
  background: #fff;
  min-height: 20px;
  word-break: break-all;
}
.picker-value.placeholder {
  color: #9aa3af;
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
.modal-foot {
  padding: 12px 16px 14px;
  border-top: 1px solid #eef1f5;
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
}
.foot-left {
  margin-right: auto;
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
}
.btn.primary {
  background: #4a9fd4;
  border-color: #3d8cbd;
  color: #fff;
  font-weight: 600;
}
.btn.danger {
  color: #dc2626;
  border-color: #f3c4c4;
}
.btn.disabled {
  opacity: 0.55;
}
</style>
