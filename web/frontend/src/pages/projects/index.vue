<template>
  <view class="page">
    <AppHeader :title="t('nav.projects')" />

    <view class="page-head">
      <text class="page-title">{{ t('nav.projects') }}</text>
      <text class="page-subtitle">{{ t('projects.subtitle') }}</text>
    </view>

    <view class="toolbar">
      <view class="fake-check" @click="includeArchived = !includeArchived">
        <view class="check-box" :class="{ checked: includeArchived }">
          <text v-if="includeArchived" class="check-mark">✓</text>
        </view>
        <text class="check-label">{{ t('projects.showArchived') }}</text>
      </view>
      <view class="btn primary" @click="openProjectModal('')">
        <text>＋ {{ t('projects.newButton') }}</text>
      </view>
    </view>

    <view class="project-list" v-if="visibleProjects.length > 0">
      <view
        class="card project-card"
        v-for="p in visibleProjects"
        :key="p.project_id"
        :class="{ archived: p.status === 'archived' }"
      >
        <view class="proj-head">
          <view class="proj-title-wrap">
            <view class="proj-title">
              <text class="proj-name">{{ p.name }}</text>
              <text class="badge" :class="p.status === 'archived' ? 'badge-gray' : 'badge-green'">
                {{ p.status === 'archived' ? t('projects.status.archived') : t('projects.status.active') }}
              </text>
            </view>
            <text class="proj-id">{{ p.project_id }}</text>
            <text class="proj-desc" v-if="p.description">{{ p.description }}</text>
          </view>
          <view class="proj-actions">
            <view class="btn small" v-if="p.knowledge && p.knowledge.repo_url" @click="openAuditModal(p)">
              <text>{{ t('projects.card.audit') }}</text>
            </view>
            <view class="btn small" @click="openProjectModal(p.project_id)">
              <text>{{ t('common.edit') }}</text>
            </view>
            <view class="btn small" v-if="p.status === 'active'" @click="archiveOne(p)">
              <text>{{ t('projects.card.archive') }}</text>
            </view>
            <view class="btn small danger" @click="confirmDelete(p)">
              <text>{{ t('common.delete') }}</text>
            </view>
          </view>
        </view>

        <view class="proj-info">
          <view class="info-box">
            <text class="info-k">{{ t('projects.knowledge.label') }}</text>
            <view class="info-v">
              <template v-if="p.knowledge && p.knowledge.type === 'object_storage' && p.knowledge.storage">
                <text class="badge badge-blue">{{ t('projects.knowledge.objectStorage') }}</text>
                <text class="faint small">{{ storageProviderShortLabel(p.knowledge.storage.provider) }}</text>
                <text class="mono small">{{ storageBucketLabel(p.knowledge.storage) }}</text>
              </template>
              <template v-if="p.knowledge && p.knowledge.type === 'local_docs'">
                <text class="badge badge-gray">{{ t('projects.knowledge.legacyLocal') }}</text>
                <text class="faint small">{{ t('projects.knowledge.legacyLocalHint') }}</text>
              </template>
              <template v-if="p.knowledge && (p.knowledge.type === 'rag' || p.knowledge.base_url)">
                <text class="badge badge-purple">{{ t('projects.knowledge.rag') }}</text>
                <text class="mono small">{{ p.knowledge.base_url }}</text>
                <text class="faint small" v-if="p.knowledge.credential_ref">
                  {{ t('projects.knowledge.credential', { ref: p.knowledge.credential_ref }) }}
                </text>
              </template>
              <template v-if="p.knowledge && p.knowledge.repo_url">
                <text class="badge badge-green">{{ t('projects.knowledge.repo') }}</text>
                <text class="mono small">{{ p.knowledge.repo_url }}</text>
                <text class="faint small" v-if="p.knowledge.repo_ref">
                  {{ t('projects.knowledge.repoRef', { ref: p.knowledge.repo_ref }) }}
                </text>
                <text class="faint small" v-if="p.knowledge.repo_path">
                  {{ t('projects.knowledge.repoPath', { path: p.knowledge.repo_path }) }}
                </text>
                <text class="faint small" v-if="p.knowledge.repo_credential && p.knowledge.repo_credential.type">
                  {{ repoCredLabel(p.knowledge.repo_credential) }}
                </text>
                <text
                  class="faint small"
                  v-if="p.knowledge.repo_protected_branches && p.knowledge.repo_protected_branches.length"
                >
                  {{ t('projects.knowledge.repoProtected', { branches: p.knowledge.repo_protected_branches.join(', ') }) }}
                </text>
              </template>
              <text class="faint small" v-if="!hasKnowledge(p)">{{ t('projects.knowledge.none') }}</text>
            </view>
          </view>

          <view class="info-box">
            <text class="info-k">{{ t('projects.publish.label') }}</text>
            <view class="info-v">
              <template v-if="p.publish && p.publish.provider">
                <text class="badge badge-blue">{{ publishProviderLabel(p.publish.provider) }}</text>
                <text class="small">
                  {{ t('projects.publish.folder') }}
                  <text class="mono">{{ p.publish.folder_token || t('projects.publish.folderEmpty') }}</text>
                </text>
                <text class="info-sub">
                  {{ t('projects.publish.scope', { scope: publishScopeLabel(p.publish.permission_scope || '') }) }}
                </text>
              </template>
              <text class="faint small" v-else>{{ t('projects.publish.none') }}</text>
            </view>
          </view>
        </view>

        <view class="mapped-block">
          <view class="mapped-head">
            <text class="mapped-k">{{ t('projects.card.mappedTitle', { count: mappedGroups(p.project_id).length }) }}</text>
            <view class="btn small ghost" v-if="p.status === 'active'" @click="openMapModalForProject(p.project_id)">
              <text>＋ {{ t('projects.card.mapGroup') }}</text>
            </view>
          </view>

          <template v-if="mappedGroups(p.project_id).length > 0">
            <view
              class="mapped-row"
              v-for="row in mappedGroups(p.project_id)"
              :key="row.workspace_id + '|' + row.group_id"
            >
              <view class="mapped-main">
                <text class="mapped-name">{{ row.groupName }}</text>
                <text class="faint small mono">{{ shortId(row.group_id) }}</text>
                <text class="badge badge-gray">{{ row.workspaceName }}</text>
                <text class="small muted">{{ t('projects.card.dispatch', { value: dispatchText(row) }) }}</text>
              </view>
              <view class="mapped-actions">
                <view class="btn small" @click="goGroupConfig(row.workspace_id)">
                  <text>{{ t('projects.card.goConfig') }}</text>
                </view>
                <view class="btn small danger" @click="unmapRow(p.project_id, row)">
                  <text>{{ t('groupSettings.group.unmap') }}</text>
                </view>
              </view>
            </view>
          </template>
          <text class="no-map" v-else>{{ t('projects.card.noMap') }}</text>
        </view>
      </view>
    </view>

    <view class="empty card" v-else-if="!store.loadingProjects">
      <text>{{ t('projects.empty') }}</text>
    </view>

    <view class="loading" v-if="store.loadingProjects">
      <text>{{ t('common.loading') }}</text>
    </view>

    <!-- 新建 / 编辑项目弹窗 -->
    <view v-if="projectModalOpen" class="modal-mask" @click="closeProjectModal">
      <view class="modal wide" @click.stop>
        <view class="modal-head">
          <text class="modal-title">{{ modalTitle }}</text>
          <text class="close" @click="closeProjectModal">×</text>
        </view>
        <view class="modal-body">
          <view class="form-row">
            <view class="field">
              <text class="field-label">{{ t('projects.modal.idLabel') }}</text>
              <input
                class="input mono"
                :class="{ disabled: editingPid !== '' }"
                :disabled="editingPid !== ''"
                v-model="pfId"
                :placeholder="t('projects.modal.idPlaceholder')"
              />
              <text class="field-help">{{ t('projects.modal.idHelp') }}</text>
            </view>
            <view class="field">
              <text class="field-label">{{ t('projects.modal.nameLabel') }}<text class="req">*</text></text>
              <input class="input" v-model="pfName" :placeholder="t('projects.modal.namePlaceholder')" />
            </view>
          </view>

          <view class="field">
            <text class="field-label">{{ t('projects.modal.descLabel') }}</text>
            <textarea class="textarea" v-model="pfDesc" :placeholder="t('projects.modal.descPlaceholder')" />
          </view>

          <view class="field">
            <text class="field-label">{{ t('projects.modal.knowledgeLabel') }}</text>
            <view class="seg">
              <view class="seg-item" :class="{ active: knowTab === 'object_storage' }" @click="knowTab = 'object_storage'">
                <text>{{ t('projects.modal.knowObjectStorage') }}</text>
                <text v-if="knowUseStorage" class="know-dot"></text>
              </view>
              <view class="seg-item" :class="{ active: knowTab === 'repo' }" @click="knowTab = 'repo'">
                <text>{{ t('projects.modal.knowRepo') }}</text>
                <text v-if="knowUseRepo" class="know-dot"></text>
              </view>
              <view class="seg-item" :class="{ active: knowTab === 'rag' }" @click="knowTab = 'rag'">
                <text>{{ t('projects.modal.knowRag') }}</text>
                <text v-if="knowUseRag" class="know-dot"></text>
              </view>
            </view>
            <text class="field-help">{{ t('projects.modal.knowTabHint') }}</text>
          </view>


                    <view v-show="knowTab === 'object_storage'">
            <view class="know-enable-row">
              <view class="seg">
                <view class="seg-item" :class="{ active: knowUseStorage }" @click="knowUseStorage = true">
                  <text>{{ t('projects.modal.knowSourceEnable') }}</text>
                </view>
                <view class="seg-item" :class="{ active: !knowUseStorage }" @click="knowUseStorage = false">
                  <text>{{ t('projects.modal.knowSourceDisable') }}</text>
                </view>
              </view>
            </view>
            <template v-if="knowUseStorage">
            <view class="field">
              <text class="field-label">{{ t('projects.modal.storageProviderLabel') }}</text>
              <view class="seg">
                <view class="seg-item" :class="{ active: pfStProvider === 'aliyun_oss' }" @click="setStorageProvider('aliyun_oss')">
                  <text>{{ t('projects.modal.storageProviderOSS') }}</text>
                </view>
                <view class="seg-item" :class="{ active: pfStProvider === 'minio' }" @click="setStorageProvider('minio')">
                  <text>{{ t('projects.modal.storageProviderMinio') }}</text>
                </view>
                <view class="seg-item" :class="{ active: pfStProvider === 's3' }" @click="setStorageProvider('s3')">
                  <text>{{ t('projects.modal.storageProviderS3') }}</text>
                </view>
              </view>
              <text class="field-help">{{ t('projects.modal.storageHelp') }}</text>
            </view>
            <view class="field">
              <text class="field-label">{{ t('projects.modal.storageEndpointLabel') }}<text class="req">*</text></text>
              <input class="input mono" v-model="pfStEndpoint" :placeholder="storageEndpointPlaceholder" />
              <text class="field-help">{{ t('projects.modal.storageEndpointHelp') }}</text>
              <text class="field-help storage-test-err" v-if="storageHttpPlain">{{ t('projects.modal.storageHttpWarn') }}</text>
            </view>
            <view class="form-row">
              <view class="field">
                <text class="field-label">{{ t('projects.modal.storageRegionLabel') }}</text>
                <input class="input mono" v-model="pfStRegion" :placeholder="t('projects.modal.storageRegionPlaceholder')" />
              </view>
              <view class="field">
                <text class="field-label">{{ t('projects.modal.storageBucketLabel') }}<text class="req">*</text></text>
                <input class="input mono" v-model="pfStBucket" :placeholder="t('projects.modal.storageBucketPlaceholder')" />
              </view>
            </view>
            <view class="field">
              <text class="field-label">{{ t('projects.modal.storagePrefixLabel') }}</text>
              <input class="input mono" v-model="pfStPrefix" :placeholder="t('projects.modal.storagePrefixPlaceholder')" />
            </view>
            <view class="form-row">
              <view class="field">
                <text class="field-label">{{ t('projects.modal.storageAKLabel') }}<text class="req">*</text></text>
                <input class="input mono" v-model="pfStAK" :placeholder="t('projects.modal.storageAKPlaceholder')" autocomplete="off" />
              </view>
              <view class="field">
                <text class="field-label">{{ t('projects.modal.storageSKLabel') }}<text class="req">*</text></text>
                <input class="input mono" type="password" v-model="pfStSK" :placeholder="storageSKPlaceholderText" />
              </view>
            </view>
            <view class="field">
              <text class="field-label">{{ t('projects.modal.storageTokenLabel') }}</text>
              <input class="input mono" type="password" v-model="pfStToken" :placeholder="storageTokenPlaceholderText" autocomplete="off" />
            </view>
            <view class="field">
              <text class="field-label">{{ t('projects.modal.storagePathStyleLabel') }}</text>
              <view class="seg">
                <view class="seg-item" :class="{ active: pfStPathStyle === 'auto' }" @click="pfStPathStyle = 'auto'">
                  <text>{{ t('projects.modal.storagePathStyleAuto') }}</text>
                </view>
                <view class="seg-item" :class="{ active: pfStPathStyle === 'path' }" @click="pfStPathStyle = 'path'">
                  <text>{{ t('projects.modal.storagePathStylePath') }}</text>
                </view>
                <view class="seg-item" :class="{ active: pfStPathStyle === 'virtual' }" @click="pfStPathStyle = 'virtual'">
                  <text>{{ t('projects.modal.storagePathStyleVirtual') }}</text>
                </view>
              </view>
            </view>
            <view class="field">
              <view class="storage-test-row">
                <view class="btn small" :class="{ disabled: storageTesting }" @click="testStorageConnection">
                  <text>{{ storageTesting ? t('projects.modal.storageTesting') : t('projects.modal.storageTestBtn') }}</text>
                </view>
                <text
                  v-if="storageTestMsg"
                  class="small storage-test-msg"
                  :class="storageTestOK ? 'storage-test-ok' : 'storage-test-err'"
                >{{ storageTestMsg }}</text>
              </view>
            </view>
            </template>
          </view>

          <view v-show="knowTab === 'repo'">
            <view class="know-enable-row">
              <view class="seg">
                <view class="seg-item" :class="{ active: knowUseRepo }" @click="knowUseRepo = true">
                  <text>{{ t('projects.modal.knowSourceEnable') }}</text>
                </view>
                <view class="seg-item" :class="{ active: !knowUseRepo }" @click="knowUseRepo = false">
                  <text>{{ t('projects.modal.knowSourceDisable') }}</text>
                </view>
              </view>
            </view>
            <template v-if="knowUseRepo">
            <view class="field">
              <text class="field-label">{{ t('projects.modal.repoLabel') }}<text class="req">*</text></text>
              <input class="input mono" v-model="pfKnowRepo" :placeholder="t('projects.modal.repoPlaceholder')" />
              <text class="field-help">{{ t('projects.modal.repoHelp') }}</text>
            </view>

            <view class="form-row">
              <view class="field">
                <text class="field-label">{{ t('projects.modal.repoRefLabel') }}</text>
                <input class="input mono" v-model="pfKnowRepoRef" :placeholder="t('projects.modal.repoRefPlaceholder')" />
                <text class="field-help">{{ t('projects.modal.repoRefHelp') }}</text>
              </view>
              <view class="field">
                <text class="field-label">{{ t('projects.modal.repoPathLabel') }}</text>
                <input class="input mono" v-model="pfKnowRepoPath" :placeholder="t('projects.modal.repoPathPlaceholder')" />
                <text class="field-help">{{ t('projects.modal.repoPathHelp') }}</text>
              </view>
            </view>

            <view class="field">
              <text class="field-label">{{ t('projects.modal.repoProtectedLabel') }}</text>
              <input class="input mono" v-model="pfRepoProtected" :placeholder="t('projects.modal.repoProtectedPlaceholder')" />
              <text class="field-help">{{ t('projects.modal.repoProtectedHelp') }}</text>
            </view>

            <view class="field">
              <text class="field-label">{{ t('projects.modal.repoAuthLabel') }}</text>
              <view class="seg">
                <view class="seg-item" :class="{ active: pfRepoAuth === '' }" @click="pfRepoAuth = ''">
                  <text>{{ t('projects.modal.repoAuthNone') }}</text>
                </view>
                <view class="seg-item" :class="{ active: pfRepoAuth === 'token' }" @click="pfRepoAuth = 'token'">
                  <text>{{ t('projects.modal.repoAuthToken') }}</text>
                </view>
                <view class="seg-item" :class="{ active: pfRepoAuth === 'ssh_key' }" @click="pfRepoAuth = 'ssh_key'">
                  <text>{{ t('projects.modal.repoAuthSsh') }}</text>
                </view>
              </view>
              <text class="field-help">{{ t('projects.modal.repoAuthHelp') }}</text>
            </view>

            <template v-if="pfRepoAuth === 'token'">
              <view class="form-row">
                <view class="field">
                  <text class="field-label">{{ t('projects.modal.repoTokenUserLabel') }}</text>
                  <input class="input mono" v-model="pfRepoUser" :placeholder="t('projects.modal.repoTokenUserPlaceholder')" />
                </view>
                <view class="field">
                  <text class="field-label">
                    {{ t('projects.modal.repoTokenLabel') }}<text class="req" v-if="!hasSavedRepoToken">*</text>
                  </text>
                  <input class="input mono" type="password" v-model="pfRepoTok" :placeholder="tokenPlaceholder" />
                </view>
              </view>
              <text class="field-help repo-auth-help">{{ t('projects.modal.repoTokenHelp') }}</text>
            </template>

            <template v-if="pfRepoAuth === 'ssh_key'">
              <view class="field">
                <text class="field-label">
                  {{ t('projects.modal.repoKeyLabel') }}<text class="req" v-if="!hasSavedRepoKey">*</text>
                </text>
                <textarea class="textarea mono" v-model="pfRepoKey" :placeholder="keyPlaceholder" />
                <text class="field-help">{{ t('projects.modal.repoKeyHelp') }}</text>
              </view>
            </template>
            </template>
          </view>

          <view v-show="knowTab === 'rag'">
            <view class="know-enable-row">
              <view class="seg">
                <view class="seg-item" :class="{ active: knowUseRag }" @click="knowUseRag = true">
                  <text>{{ t('projects.modal.knowSourceEnable') }}</text>
                </view>
                <view class="seg-item" :class="{ active: !knowUseRag }" @click="knowUseRag = false">
                  <text>{{ t('projects.modal.knowSourceDisable') }}</text>
                </view>
              </view>
            </view>
            <template v-if="knowUseRag">
            <view class="field">
              <text class="field-label">{{ t('projects.modal.ragBaseLabel') }}<text class="req">*</text></text>
              <input class="input mono" v-model="pfKnowBase" :placeholder="t('projects.modal.ragBasePlaceholder')" />
            </view>
            <view class="field">
              <text class="field-label">{{ t('projects.modal.ragCredLabel') }}</text>
              <input class="input mono" v-model="pfKnowCred" :placeholder="t('projects.modal.ragCredPlaceholder')" />
              <text class="field-help">{{ t('projects.modal.ragCredHelp') }}</text>
            </view>
            </template>
          </view>

          <view class="field" style="margin-top: 14px">
            <text class="field-label">{{ t('projects.modal.publishLabel') }}</text>
            <view class="form-row">
              <picker mode="selector" :range="providerLabels" :value="providerIndex" @change="onProviderChange">
                <view class="picker-value">{{ providerLabels[providerIndex] || providerLabels[0] }}</view>
              </picker>
              <picker mode="selector" :range="scopeLabels" :value="scopeIndex" @change="onScopeChange">
                <view class="picker-value">{{ scopeLabels[scopeIndex] || scopeLabels[0] }}</view>
              </picker>
            </view>
          </view>

          <view class="field" v-if="publishProvider !== ''">
            <text class="field-label">{{ t('projects.modal.folderLabel') }}</text>
            <input class="input mono" v-model="pfFolder" :placeholder="t('projects.modal.folderPlaceholder')" />
            <text class="field-help">{{ t('projects.modal.folderHelp') }}</text>
          </view>
        </view>
        <view class="modal-foot">
          <view class="btn" @click="closeProjectModal"><text>{{ t('common.cancel') }}</text></view>
          <view class="btn primary" :class="{ disabled: projectSaving }" @click="saveProject">
            <text>{{ t('projects.modal.save') }}</text>
          </view>
        </view>
      </view>
    </view>

    <!-- Git 代理审计弹窗 -->
    <view v-if="auditModalOpen" class="modal-mask" @click="closeAuditModal">
      <view class="modal wide" @click.stop>
        <view class="modal-head">
          <text class="modal-title">{{ t('projects.audit.title', { name: auditProjectName }) }}</text>
          <text class="close" @click="closeAuditModal">×</text>
        </view>
        <view class="modal-body">
          <view class="audit-toolbar">
            <view class="btn small" @click="loadAudit"><text>{{ t('common.refresh') }}</text></view>
          </view>
          <text class="faint small" v-if="auditLoading">{{ t('projects.audit.loading') }}</text>
          <text class="faint small" v-else-if="auditItems.length === 0">{{ t('projects.audit.empty') }}</text>
          <view class="audit-list" v-else>
            <view class="audit-row" v-for="(it, idx) in auditItems" :key="idx">
              <view class="audit-line">
                <text class="badge" :class="it.status === 200 ? 'badge-green' : 'badge-gray'">
                  {{ it.status === 200 ? t('projects.audit.ok') : t('projects.audit.fail') }}
                </text>
                <text class="badge badge-blue">{{ auditActionLabel(it) }}</text>
                <text class="mono small">{{ formatAuditTime(it.time) }}</text>
                <text class="faint small">{{ t('projects.audit.ms', { ms: it.duration_ms }) }}</text>
                <text class="faint small">{{ t('projects.audit.scope', { scope: it.scope }) }}</text>
              </view>
              <text class="small" v-if="it.refs && it.refs.length">{{ t('projects.audit.refs', { refs: it.refs.join(', ') }) }}</text>
              <text class="small audit-err" v-if="it.error">{{ t('projects.audit.error', { msg: it.error }) }}</text>
            </view>
          </view>
        </view>
        <view class="modal-foot">
          <view class="btn" @click="closeAuditModal"><text>{{ t('projects.audit.close') }}</text></view>
        </view>
      </view>
    </view>

    <!-- 关联群 / 派活管理员弹窗（从项目进入：项目固定，选账号与群） -->
    <GroupMapModal
      :visible="mapModalOpen"
      mode="project"
      :project-id="mapProjectId"
      @close="mapModalOpen = false"
    />

    <TabBar current="projects" />
  </view>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useSuperAgentStore } from '@/stores/superAgent'
import { useAuthStore } from '@/stores/auth'
import { useLocale } from '@/composables/useLocale'
import { fetchGitProxyAudits, testObjectStorage } from '@/api'
import type {
  GitProxyAudit,
  ObjectStorageConfig,
  ObjectStorageView,
  ProjectGroupView,
  ProjectRequest,
  ProjectView,
  RepoCredentialConfig,
  RepoCredentialView,
} from '@/api/types'
import AppHeader from '@/components/AppHeader.vue'
import TabBar from '@/components/TabBar.vue'
import GroupMapModal from '@/components/GroupMapModal.vue'

interface MappedGroupRow extends ProjectGroupView {
  groupName: string
  workspaceName: string
}

const store = useSuperAgentStore()
const authStore = useAuthStore()
const { t } = useLocale()

const includeArchived = ref(false)
const mapModalOpen = ref(false)
const mapProjectId = ref('')
const auditModalOpen = ref(false)
const auditProjectId = ref('')
const auditProjectName = ref('')
const auditItems = ref<GitProxyAudit[]>([])
const auditLoading = ref(false)

const projectModalOpen = ref(false)
const projectSaving = ref(false)
const editingPid = ref('')
const pfId = ref('')
const pfName = ref('')
const pfDesc = ref('')
const knowTab = ref<'object_storage' | 'repo' | 'rag'>('object_storage')
const knowUseStorage = ref(false)
const knowUseRepo = ref(false)
const knowUseRag = ref(false)
const pfStProvider = ref<'aliyun_oss' | 'minio' | 's3'>('aliyun_oss')
const pfStEndpoint = ref('https://s3.oss-cn-hangzhou.aliyuncs.com')
const pfStRegion = ref('cn-hangzhou')
const pfStBucket = ref('')
const pfStPrefix = ref('')
const pfStAK = ref('')
const pfStSK = ref('')
const pfStToken = ref('')
const pfStPathStyle = ref('auto')
const savedHasStorageSK = ref(false)
const savedHasStorageToken = ref(false)
const savedStorageAK = ref('')
const storageTesting = ref(false)
const storageTestOK = ref(false)
const storageTestMsg = ref('')
const pfKnowBase = ref('')
const pfKnowCred = ref('')
const pfKnowRepo = ref('')
const pfKnowRepoRef = ref('')
const pfKnowRepoPath = ref('')
const pfRepoProtected = ref('')
const pfRepoAuth = ref<'' | 'token' | 'ssh_key'>('')
const pfRepoUser = ref('')
const pfRepoTok = ref('')
const pfRepoKey = ref('')
const savedCredType = ref('')
const savedHasToken = ref(false)
const savedHasKey = ref(false)
const publishProvider = ref<'' | 'feishu_docs' | 'tencent_docs'>('')
const publishScope = ref<'tenant_readable' | 'assigned_only'>('tenant_readable')
const pfFolder = ref('')

const providerValues = ['', 'feishu_docs', 'tencent_docs']
const scopeValues = ['tenant_readable', 'assigned_only']
const providerLabels = computed(() => [
  t('projects.modal.publishNone'),
  t('projects.modal.publishFeishu'),
  t('projects.modal.publishTencent'),
])
const scopeLabels = computed(() => [
  t('projects.modal.scopeTenantOption'),
  t('projects.modal.scopeAssignedOption'),
])
const providerIndex = computed(() => Math.max(0, providerValues.indexOf(publishProvider.value)))
const scopeIndex = computed(() => Math.max(0, scopeValues.indexOf(publishScope.value)))

const visibleProjects = computed(() =>
  store.projects.filter((p) => includeArchived.value || p.status === 'active'),
)

const modalTitle = computed(() =>
  editingPid.value ? t('projects.modal.editTitle') : t('projects.modal.createTitle'),
)

// 编辑已有凭据时，密钥输入框留空表示保持不变。
const hasSavedRepoToken = computed(() => savedCredType.value === 'token' && savedHasToken.value)
const hasSavedRepoKey = computed(() => savedCredType.value === 'ssh_key' && savedHasKey.value)
const tokenPlaceholder = computed(() =>
  hasSavedRepoToken.value
    ? t('projects.modal.repoTokenSavedPlaceholder')
    : t('projects.modal.repoTokenPlaceholder'),
)
const keyPlaceholder = computed(() =>
  hasSavedRepoKey.value
    ? t('projects.modal.repoKeySavedPlaceholder')
    : t('projects.modal.repoKeyPlaceholder'),
)

const storageEndpointPlaceholder = computed(() =>
  pfStProvider.value === 'minio'
    ? t('projects.modal.storageEndpointPlaceholderMinio')
    : t('projects.modal.storageEndpointPlaceholderOSS'),
)
const storageSKPlaceholderText = computed(() =>
  savedHasStorageSK.value && pfStAK.value.trim() === savedStorageAK.value
    ? t('projects.modal.storageSKSavedPlaceholder')
    : t('projects.modal.storageSKPlaceholder'),
)
const storageTokenPlaceholderText = computed(() =>
  savedHasStorageToken.value
    ? t('projects.modal.storageTokenSavedPlaceholder')
    : t('projects.modal.storageTokenPlaceholder'),
)
const storageHttpPlain = computed(() => pfStEndpoint.value.trim().toLowerCase().startsWith('http://'))

function defaultStorageEndpoint(p: string): string {
  if (p === 'minio') return 'http://127.0.0.1:9000'
  if (p === 's3') return 'https://s3.amazonaws.com'
  return 'https://s3.oss-cn-hangzhou.aliyuncs.com'
}

function setStorageProvider(p: 'aliyun_oss' | 'minio' | 's3') {
  if (p === pfStProvider.value) return
  const prevDefaultEp = defaultStorageEndpoint(pfStProvider.value)
  const ep = pfStEndpoint.value.trim()
  if (!ep || ep === prevDefaultEp) pfStEndpoint.value = defaultStorageEndpoint(p)
  const region = pfStRegion.value.trim()
  if (!region || region === 'cn-hangzhou' || region === 'us-east-1') {
    pfStRegion.value = p === 'aliyun_oss' ? 'cn-hangzhou' : 'us-east-1'
  }
  pfStProvider.value = p
  storageTestMsg.value = ''
}

function storageProviderShortLabel(provider?: string): string {
  if (provider === 'minio') return t('projects.modal.storageProviderMinio')
  if (provider === 's3') return t('projects.modal.storageProviderS3')
  return t('projects.modal.storageProviderOSS')
}

function storageBucketLabel(st: ObjectStorageView): string {
  const p = (st.prefix || '').replace(/^\/+|\/+$/g, '')
  return p ? `${st.bucket || ''}/${p}` : st.bucket || ''
}

function repoCredLabel(cred: RepoCredentialView): string {
  if (cred.type === 'token') {
    return t('projects.knowledge.repoCredToken', { user: cred.username || 'oauth2' })
  }
  return t('projects.knowledge.repoCredSsh')
}

function notify(message: string) {
  uni.showToast({ title: message, icon: 'none', duration: 2200 })
}

onMounted(async () => {
  if (!authStore.isAuthenticated()) {
    uni.reLaunch({ url: '/pages/login/index' })
    return
  }
  try {
    await store.loadProjectsPage()
  } catch (e: any) {
    notify(e?.message || t('common.unknown'))
  }
})

function hasKnowledge(p: ProjectView): boolean {
  const k = p.knowledge || {}
  return k.type === 'object_storage' || k.type === 'rag' || !!k.repo_url || !!k.base_url
}

function shortId(id: string): string {
  return id && id.length > 18 ? `${id.slice(0, 8)}…${id.slice(-6)}` : id
}

function publishProviderLabel(provider: string): string {
  return provider === 'tencent_docs' ? t('projects.publish.tencent') : t('projects.publish.feishu')
}

function publishScopeLabel(scope: string): string {
  return scope === 'assigned_only' ? t('projects.publish.scopeAssigned') : t('projects.publish.scopeTenant')
}

function dispatchText(row: MappedGroupRow): string {
  if (row.dispatch_admins.includes('*')) return t('projects.card.dispatchAll')
  if (row.dispatch_admins.length > 0) {
    return row.dispatch_admins.map((id) => row.dispatch_admin_names?.[id] || id).join(', ')
  }
  return t('projects.card.dispatchNone')
}

function mappedGroups(projectId: string): MappedGroupRow[] {
  return (store.projectGroups[projectId] || []).map((row) => ({
    ...row,
    groupName: store.groupNameOf(row.workspace_id, row.group_id) || t('groupSettings.group.unnamed'),
    workspaceName: store.workspaceNameOf(row.workspace_id),
  }))
}

function goGroupConfig(workspaceId: string) {
  store.selectedWorkspaceId = workspaceId
  uni.reLaunch({ url: `/pages/group-settings/index?ws=${encodeURIComponent(workspaceId)}` })
}

function openMapModalForProject(projectId: string) {
  mapProjectId.value = projectId
  mapModalOpen.value = true
}

async function unmapRow(projectId: string, row: MappedGroupRow) {
  try {
    await store.unmapGroup(projectId, row.workspace_id, row.group_id)
    notify(t('projects.toast.unmapped', { name: row.groupName }))
  } catch (e: any) {
    notify(e?.message || t('common.unknown'))
  }
}

async function archiveOne(project: ProjectView) {
  try {
    await store.archiveProjectById(project.project_id)
    notify(t('projects.toast.archived', { name: project.name }))
  } catch (e: any) {
    notify(e?.message || t('common.unknown'))
  }
}

function confirmDelete(project: ProjectView) {
  uni.showModal({
    title: t('projects.confirmDelete.title'),
    content: t('projects.confirmDelete.content', { name: project.name }),
    confirmText: t('common.delete'),
    cancelText: t('common.cancel'),
    success: (res) => {
      if (!res.confirm) return
      void removeOne(project)
    },
  })
}

async function removeOne(project: ProjectView) {
  try {
    await store.removeProject(project.project_id)
    notify(t('projects.toast.deleted', { name: project.name }))
  } catch (e: any) {
    notify(e?.message || t('common.unknown'))
  }
}

function openProjectModal(projectId: string) {
  editingPid.value = projectId
  const p = projectId ? store.projectOf(projectId) : null
  pfId.value = p ? p.project_id : ''
  pfName.value = p ? p.name : ''
  pfDesc.value = p ? p.description : ''
  const k = (p && p.knowledge) || {}
  knowUseStorage.value = k.type === 'object_storage' || k.type === 'local_docs' || !!k.storage
  knowUseRepo.value = !!k.repo_url
  knowUseRag.value = k.type === 'rag' || !!k.base_url
  knowTab.value = knowUseStorage.value
    ? 'object_storage'
    : knowUseRepo.value
      ? 'repo'
      : knowUseRag.value
        ? 'rag'
        : 'object_storage'
  const st = k.storage || {}
  pfStProvider.value = st.provider === 'minio' || st.provider === 's3' ? st.provider : 'aliyun_oss'
  pfStEndpoint.value = st.endpoint || defaultStorageEndpoint(pfStProvider.value)
  pfStRegion.value = st.region || (pfStProvider.value === 'aliyun_oss' ? 'cn-hangzhou' : 'us-east-1')
  pfStBucket.value = st.bucket || ''
  pfStPrefix.value = st.prefix || ''
  pfStAK.value = st.access_key_id || ''
  pfStSK.value = ''
  pfStToken.value = ''
  pfStPathStyle.value = st.path_style || 'auto'
  savedHasStorageSK.value = !!st.has_secret_key
  savedHasStorageToken.value = !!st.has_security_token
  savedStorageAK.value = st.access_key_id || ''
  storageTesting.value = false
  storageTestOK.value = false
  storageTestMsg.value = ''
  pfKnowBase.value = k.base_url || ''
  pfKnowCred.value = k.credential_ref || ''
  pfKnowRepo.value = k.repo_url || ''
  pfKnowRepoRef.value = k.repo_ref || ''
  pfKnowRepoPath.value = k.repo_path || ''
  pfRepoProtected.value = (k.repo_protected_branches || []).join(', ')
  const rc = k.repo_credential || {}
  pfRepoAuth.value = rc.type === 'token' || rc.type === 'ssh_key' ? rc.type : ''
  pfRepoUser.value = rc.type === 'token' ? rc.username || '' : ''
  pfRepoTok.value = ''
  pfRepoKey.value = ''
  savedCredType.value = rc.type || ''
  savedHasToken.value = !!rc.has_token
  savedHasKey.value = !!rc.has_private_key
  const pb = (p && p.publish) || {}
  publishProvider.value = pb.provider === 'feishu_docs' || pb.provider === 'tencent_docs' ? pb.provider : ''
  publishScope.value = pb.permission_scope === 'assigned_only' ? 'assigned_only' : 'tenant_readable'
  pfFolder.value = pb.folder_token || ''
  projectModalOpen.value = true
}

function closeProjectModal() {
  projectModalOpen.value = false
}

function onProviderChange(e: any) {
  const idx = Number(e?.detail?.value ?? 0)
  const value = providerValues[idx] || ''
  publishProvider.value = value === 'feishu_docs' || value === 'tencent_docs' ? value : ''
}

function onScopeChange(e: any) {
  const idx = Number(e?.detail?.value ?? 0)
  publishScope.value = scopeValues[idx] === 'assigned_only' ? 'assigned_only' : 'tenant_readable'
}

function buildStoragePayload(): ObjectStorageConfig | null {
  const endpoint = pfStEndpoint.value.trim()
  const bucket = pfStBucket.value.trim()
  const ak = pfStAK.value.trim()
  const sk = pfStSK.value.trim()
  if (!/^https?:\/\//i.test(endpoint)) {
    notify(t('projects.modal.errStorageEndpoint'))
    return null
  }
  if (!bucket) {
    notify(t('projects.modal.errStorageBucket'))
    return null
  }
  if (!ak) {
    notify(t('projects.modal.errStorageAK'))
    return null
  }
  if (!sk && !(savedHasStorageSK.value && ak === savedStorageAK.value)) {
    notify(t('projects.modal.errStorageSK'))
    return null
  }
  const out: ObjectStorageConfig = {
    provider: pfStProvider.value,
    endpoint,
    region: pfStRegion.value.trim(),
    bucket,
    access_key_id: ak,
    path_style: pfStPathStyle.value,
  }
  const prefix = pfStPrefix.value.trim()
  if (prefix) out.prefix = prefix
  if (sk) out.secret_access_key = sk
  const token = pfStToken.value.trim()
  if (token) out.security_token = token
  return out
}

async function testStorageConnection() {
  if (storageTesting.value) return
  const st = buildStoragePayload()
  if (!st) return
  storageTesting.value = true
  try {
    const res = await testObjectStorage(st, editingPid.value || undefined)
    storageTestOK.value = res.ok
    if (res.ok) {
      const files = (res.sample_files || []).slice(0, 3).join(', ')
      storageTestMsg.value =
        t('projects.modal.storageTestOk', { count: res.sample_count ?? 0 }) +
        (files ? t('projects.modal.storageTestOkFiles', { files }) : '')
    } else {
      storageTestMsg.value = res.error || t('common.unknown')
    }
  } catch (e: any) {
    storageTestOK.value = false
    storageTestMsg.value = e?.message || t('common.unknown')
  } finally {
    storageTesting.value = false
  }
}

async function saveProject() {
  if (projectSaving.value) return
  const editing = editingPid.value
  if (editing && !store.projectOf(editing)) {
    notify(t('projects.modal.errProjectMissing'))
    return
  }
  const name = pfName.value.trim()
  if (!name) {
    notify(t('projects.modal.errNameRequired'))
    return
  }

  const req: ProjectRequest = {
    name,
    description: pfDesc.value.trim(),
    knowledge: {},
    publish: {},
  }

  if (knowUseStorage.value) {
    const storage = buildStoragePayload()
    if (!storage) return
    req.knowledge = { ...(req.knowledge || {}), type: 'object_storage', storage }
  }
  if (knowUseRag.value) {
    const base = pfKnowBase.value.trim()
    if (!/^https?:\/\//.test(base)) {
      notify(t('projects.modal.errBaseRequired'))
      return
    }
    req.knowledge = { ...(req.knowledge || {}), base_url: base }
    if (!knowUseStorage.value) req.knowledge.type = 'rag'
    const cred = pfKnowCred.value.trim()
    if (cred) req.knowledge.credential_ref = cred
  }
  const repoUrl = knowUseRepo.value ? pfKnowRepo.value.trim() : ''
  const repoRef = knowUseRepo.value ? pfKnowRepoRef.value.trim() : ''
  const repoPath = knowUseRepo.value ? pfKnowRepoPath.value.trim() : ''
  const repoProtected = knowUseRepo.value
    ? pfRepoProtected.value
        .split(/[,，\s]+/)
        .map((v) => v.trim().replace(/^refs\/heads\//, ''))
        .filter((v, i, arr) => v !== '' && arr.indexOf(v) === i)
    : []
  if (knowUseRepo.value && !repoUrl) {
    notify(t('projects.modal.errRepoUrlRequired'))
    return
  }
  if (repoUrl.toLowerCase().startsWith('git://')) {
    notify(t('projects.modal.errRepoGitProtocol'))
    return
  }
  if (repoUrl) {
    req.knowledge = { ...(req.knowledge || {}), repo_url: repoUrl }
    if (repoRef) req.knowledge = { ...(req.knowledge || {}), repo_ref: repoRef }
    if (repoPath) req.knowledge = { ...(req.knowledge || {}), repo_path: repoPath }
    req.knowledge = { ...(req.knowledge || {}), repo_protected_branches: repoProtected }
    if (pfRepoAuth.value === 'token') {
      const cred: RepoCredentialConfig = { type: 'token' }
      const user = pfRepoUser.value.trim()
      if (user) cred.username = user
      const tok = pfRepoTok.value.trim()
      if (tok) {
        cred.token = tok
      } else if (!hasSavedRepoToken.value) {
        notify(t('projects.modal.errRepoTokenRequired'))
        return
      }
      req.knowledge = { ...(req.knowledge || {}), repo_credential: cred }
    } else if (pfRepoAuth.value === 'ssh_key') {
      const cred: RepoCredentialConfig = { type: 'ssh_key' }
      const key = pfRepoKey.value.trim()
      if (key) {
        cred.private_key = key
      } else if (!hasSavedRepoKey.value) {
        notify(t('projects.modal.errRepoKeyRequired'))
        return
      }
      req.knowledge = { ...(req.knowledge || {}), repo_credential: cred }
    }
  }

  if (publishProvider.value !== '') {
    req.publish = {
      provider: publishProvider.value,
      permission_scope: publishScope.value,
      folder_token: pfFolder.value.trim(),
    }
  }

  if (!editing) {
    const id = pfId.value.trim()
    if (!id) {
      notify(t('projects.modal.errIdRequired'))
      return
    }
    if (!/^[A-Za-z0-9_]{1,64}$/.test(id)) {
      notify(t('projects.modal.errBadId'))
      return
    }
    if (store.projectOf(id)) {
      notify(t('projects.toast.idExists', { id }))
      return
    }
    req.project_id = id
  }

  projectSaving.value = true
  try {
    await store.saveProject(editing || null, req)
    projectModalOpen.value = false
    if (editing) notify(t('projects.toast.saved', { name }))
    else notify(t('projects.toast.created', { name }))
  } catch (e: any) {
    notify(e?.message || t('common.unknown'))
  } finally {
    projectSaving.value = false
  }
}

function openAuditModal(p: ProjectView) {
  auditProjectId.value = p.project_id
  auditProjectName.value = p.name
  auditItems.value = []
  auditModalOpen.value = true
  void loadAudit()
}

function closeAuditModal() {
  auditModalOpen.value = false
}

async function loadAudit() {
  if (auditLoading.value) return
  auditLoading.value = true
  try {
    const res = await fetchGitProxyAudits(auditProjectId.value, 50)
    auditItems.value = res.items || []
  } catch (e: any) {
    auditItems.value = []
    notify(e?.message || t('common.unknown'))
  } finally {
    auditLoading.value = false
  }
}

function auditActionLabel(it: GitProxyAudit): string {
  if (it.action === 'push') return t('projects.audit.push')
  if (it.op === 'info/refs') return t('projects.audit.infoRefs')
  return t('projects.audit.fetch')
}

function formatAuditTime(ms: number): string {
  const d = new Date(ms)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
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
.toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  margin-bottom: 12px;
}
.fake-check {
  display: flex;
  align-items: center;
  gap: 6px;
}
.check-box {
  width: 16px;
  height: 16px;
  border-radius: 4px;
  border: 1px solid #c5cedb;
  background: #fff;
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}
.check-box.checked {
  background: #4a9fd4;
  border-color: #3d8cbd;
}
.check-mark {
  color: #fff;
  font-size: 11px;
  line-height: 1;
  font-weight: 700;
}
.check-label {
  font-size: 12.5px;
  color: #6b7280;
}
.project-list {
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.card {
  background: #fff;
  border: 1px solid #e3e6ec;
  border-radius: 14px;
  box-shadow: 0 1px 3px rgba(16, 24, 40, 0.06);
}
.project-card {
  padding: 14px;
}
.project-card.archived {
  opacity: 0.82;
  background: #fbfcfd;
}
.proj-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 10px;
  flex-wrap: wrap;
}
.proj-title-wrap {
  min-width: 0;
  flex: 1;
}
.proj-title {
  display: flex;
  align-items: center;
  gap: 7px;
  flex-wrap: wrap;
}
.proj-name {
  font-size: 15px;
  font-weight: 600;
  color: #1f2a3d;
  word-break: break-all;
}
.proj-id {
  display: block;
  font-size: 11.5px;
  color: #9aa3af;
  margin-top: 2px;
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  word-break: break-all;
}
.proj-desc {
  display: block;
  font-size: 12.5px;
  color: #6b7280;
  margin-top: 5px;
  line-height: 1.6;
}
.proj-actions {
  display: flex;
  gap: 6px;
  flex-wrap: wrap;
  flex-shrink: 0;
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
.badge-gray {
  color: #5b6573;
  background: #eef1f5;
}
.badge-blue {
  color: #16689b;
  background: #eaf5fb;
}
.badge-purple {
  color: #6d28d9;
  background: #ede9fe;
}
.proj-info {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
  margin-top: 12px;
}
.info-box {
  background: #f7f9fb;
  border: 1px solid #eef1f5;
  border-radius: 10px;
  padding: 9px 11px;
  min-width: 0;
}
.info-k {
  display: block;
  font-size: 11px;
  color: #9aa3af;
  margin-bottom: 4px;
}
.info-v {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
  font-size: 12.5px;
  color: #334;
  word-break: break-all;
}
.info-sub {
  display: block;
  width: 100%;
  font-size: 11.5px;
  color: #6b7280;
  margin-top: 2px;
}
.mapped-block {
  margin-top: 12px;
  padding-top: 10px;
  border-top: 1px dashed #eef1f5;
}
.mapped-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 6px;
}
.mapped-k {
  font-size: 11px;
  color: #9aa3af;
}
.mapped-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
  background: #f7f9fb;
  border: 1px solid #eef1f5;
  border-radius: 10px;
  padding: 8px 10px;
}
.mapped-row + .mapped-row {
  margin-top: 6px;
}
.mapped-main {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
  min-width: 0;
  flex: 1;
}
.mapped-name {
  font-size: 12.5px;
  font-weight: 600;
  color: #334;
  word-break: break-all;
}
.mapped-actions {
  display: flex;
  gap: 6px;
  flex-shrink: 0;
}
.no-map {
  display: block;
  font-size: 12px;
  color: #9aa3af;
  padding: 4px 0;
  line-height: 1.6;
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
.btn.ghost {
  border-color: transparent;
  background: transparent;
  color: #3d8cbd;
}
.btn.disabled {
  opacity: 0.55;
}
.empty {
  padding: 34px 18px;
  text-align: center;
  color: #6b7280;
  font-size: 13px;
  line-height: 1.7;
}
.loading {
  text-align: center;
  color: #6b7280;
  font-size: 13px;
  padding: 18px 0;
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
  padding: 36px 14px 24px;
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
.modal.wide {
  max-width: 600px;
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
.modal-foot {
  padding: 12px 16px 14px;
  border-top: 1px solid #eef1f5;
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
}
.form-row {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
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
.storage-test-row {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}
.storage-test-msg {
  flex: 1;
  min-width: 180px;
  line-height: 1.5;
  word-break: break-word;
}
.storage-test-ok {
  color: #16803c;
}
.storage-test-err {
  color: #d4380d;
}
.field-help {
  display: block;
  font-size: 11.5px;
  color: #9aa3af;
  margin-top: 4px;
  line-height: 1.5;
}
.repo-auth-help {
  margin: -6px 0 12px;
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
.input.disabled {
  background: #f3f5f8;
  color: #6b7280;
}
.textarea {
  width: 100%;
  border: 1px solid #d5dbe4;
  border-radius: 9px;
  padding: 8px 10px;
  font-size: 13px;
  color: #222;
  background: #fff;
  box-sizing: border-box;
  min-height: 62px;
  line-height: 1.5;
}
.picker-value {
  border: 1px solid #d5dbe4;
  border-radius: 9px;
  padding: 8px 10px;
  font-size: 12.5px;
  color: #222;
  background: #fff;
  min-height: 20px;
  height: 36px;
  display: flex;
  align-items: center;
  box-sizing: border-box;
  word-break: break-all;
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
  padding: 6px 4px;
  font-size: 12px;
  color: #6b7280;
}
.seg-item.active {
  background: #fff;
  color: #1d3557;
  font-weight: 600;
  box-shadow: 0 1px 3px rgba(0, 0, 0, 0.08);
}
@media (max-width: 820px) {
  .proj-info {
    grid-template-columns: 1fr;
  }
  .form-row {
    grid-template-columns: 1fr;
  }
}
.know-dot {
  display: inline-block;
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: #16a34a;
  margin-left: 6px;
  vertical-align: middle;
}
.know-enable-row {
  margin-bottom: 14px;
  max-width: 280px;
}
.audit-toolbar {
  display: flex;
  justify-content: flex-end;
  margin-bottom: 10px;
}
.audit-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
  max-height: 55vh;
  overflow-y: auto;
}
.audit-row {
  border: 1px solid #e3e6ec;
  border-radius: 10px;
  padding: 8px 10px;
  background: #fafbfc;
}
.audit-line {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  margin-bottom: 4px;
}
.audit-err {
  color: #c0392b;
  word-break: break-all;
}
</style>
