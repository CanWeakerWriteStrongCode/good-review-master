/**
 * superagent — good-review 与 DeepSeek harness 的对接插件。
 *
 * 职责（MVP）：
 *   1. 每个 (workspace_id, group_id) 对应一个长期根 Session（harness 里的一个窗口），
 *      sessionId 回写 Go 的 group_settings.harness_session_id；启动时从 Go 拉回映射。
 *   2. HTTP 回环入口：/channel/inbound 把任务指令投进根会话（followup），/channel/cancel 取消子代理，
 *      /channel/health 返回映射状态。
 *   3. super agent 工具：send_group_message / dispatch_task / revise_task / approve_task /
 *      cancel_task / list_tasks / get_task；子代理通过内嵌 MCP（good-review）读项目知识文件。
 *
 * 配置从启动环境读取（统一使用平台层 HARNESS_HUB_ 前缀）：
 *   HARNESS_HUB_URL             平台控制面地址（默认 http://127.0.0.1:17090）
 *   HARNESS_HUB_INTERNAL_TOKEN  内部接口 Bearer token（secret.yaml 的 harness_token，本地模式）
 *   HARNESS_HUB_SESSION_TOKEN   会话级短期令牌（平台沙箱拉取模式，pst_）
 *   HARNESS_HUB_PLUGIN_PORT     插件 HTTP 回环端口（默认 19300）
 *   HARNESS_HUB_SESSION_CWD     根会话工作目录（默认 process.cwd()）
 *   HARNESS_HUB_OUTBOX_FILE     离线结果队列文件（默认 <SESSION_CWD>/superagent-outbox.json）
 *   HARNESS_HUB_PLUGIN_BUILD    启动时注入的插件内容指纹（/channel/health 返回，供主程序判断在线实例是否最新）
 *
 * 断线与补发：good-review 项目关闭期间，插件把需要回调项目的写请求（发群消息、任务台账同步、
 * 任务事件、会话映射）落到本地 outbox 队列并持久化；子代理完成的结果照常记录。项目重新启动后，
 * 插件探测到 /internal/channel/health 恢复即按顺序补发，同时刷新群窗口映射。
 */
import { execFile } from 'node:child_process'
import { createHash, randomUUID } from 'node:crypto'
import fs from 'node:fs'
import http from 'node:http'
import path from 'node:path'
import { createUserMessage } from '@deepseek-ai/dsh-llm'
import { defineTool } from '@deepseek-ai/dsh-tools'

export const name = 'superagent'
export const inject = ['tools', 'agents', 'systemPrompt']

// 根会话的静态角色与规则放进 system prompt，只在首次 admission 时进入会话记录，
// 不再随每轮消息重复追加；每轮消息只保留会变化的上下文和群友正文。
const ROOT_RULES = [
  '【角色】你是本群（机器人 × QQ群）的项目任务 super agent，只服务这个群窗口。',
  '规则：',
  '1) 群友只看得到 send_group_message 发出的内容，你在会话里打的普通文字他们完全看不到。因此每一轮结束前，无论结论、进度还是失败说明，都必须调用 send_group_message 发到群里，一次都不许省。',
  '2) super agent 不亲自执行系统命令：不要调用 pwsh/bash/cua_run_code 等执行工具去查电脑状态或跑命令。需要执行命令、操作电脑、查实时信息的问题，用 dispatch_task 派子代理去做。',
  '3) #项目查询：收到后必须调用 dispatch_query(question=<原问题>) 启动一次性只读查询子代理（任务 kind=project_query、status=querying，没有计划/批准流程）；你不要自己用 MCP 或任何工具去查答案。子代理完成通知回到本会话后，把它的报告内容与来源用 send_group_message 发到群里（省略 mention 默认 @ 本轮发起人、省略 reply_to 默认引用本轮原消息，不用自己填），不要调用 update_task（查询任务状态由插件自动回写）。',
  '4) #新建任务/普通派活：用 dispatch_task 启动子代理出计划，完成后用 update_task 记录 plan/doc_name 并置 plan_review，再在群里汇报；收到子代理完成通知后先 update_task 再汇报。',
  '5) #修改任务：在每轮用户消息的【本群进行中任务】里按 doc_name 逐字符全匹配找到对应任务号（如 t12；必要时再调 list_tasks），然后调用 revise_task(task_id, doc_name, feedback) 把意见发给同一个子代理窗口；匹配不到就直接在群里说明没有该文档名的评审中任务，禁止猜测或改动其它任务。',
  '6) #开始任务：同样按 doc_name 全匹配找到任务号后调用 approve_task(task_id, doc_name)；取消用 cancel_task。',
  '7) 需要核对项目资料或代码时：群聊历史用 mcp__good-review__search_project_messages / get_message_context；群文件、群图片先读当前工作区 cwd 下 knowledge/manifest.json（只索引群文件和图片，只读不要改）获取清单，若对应相对 path 的本地文件已存在直接读，不存在（如远程沙箱按需模式）则用本地工具 download_group_file(path) 下载到本地后再读；项目云文档（OSS/MinIO）先用 mcp__good-review__list_project_docs / search_project_docs 查清单，要看具体文件用本地工具 download_project_doc（传 path）按需下载到本地 knowledge/docs/，拿到返回的本地 path 后用本地文件工具读取；代码仓库用本地工具 pull_project_code 首次克隆到本地 code/（会自动配置 git 代理 remote，真实凭据由服务端注入，不要试图读取或索取凭据）；之后可直接在 code/ 里用原生 git 命令（git fetch/pull/checkout/merge/add/commit/push 等，远端地址就是代理）；远端分支用 list_project_branches 或 git ls-remote origin；push 也可用原生 git push 或 push_project_code(branch=分支名)，代理只允许推送分支、禁止删除分支、受保护分支会被拒绝，非快进会被远端拒绝；若 git 报认证失败/401 说明代理令牌过期，重新调用 pull_project_code 刷新 remote 令牌；图片在 manifest.images（含 msg_id、发送人、时间、description 描述与 path），若当前客户端不能直接把本地图片文件当图像读取，用 mcp__good-review__view_image 并传 scope（取每轮用户消息【会话身份】里的 scope 值）+ image_id（i<id>）；read_project_doc 与 list/search/read_project_file MCP 仅作快速预览兜底。调用云文档 MCP 时只传 scope（取【会话身份】里的 scope 值）；本地工具（download_project_doc / pull_project_code / push_project_code / list_project_branches）都不用传 scope（自动识别当前会话身份）；资料里没有的内容就如实说没有，禁止编造。',
  '8) 每轮用户消息里 dispatch_allowed=false 时禁止 dispatch_task/update_task/approve_task/revise_task/cancel_task 等写操作；send_group_message、dispatch_query、list_tasks、get_task 不受限制。',
  '9) 工具参数里的短号：任务号形如 t12，消息号形如 m1024，成员号形如 u45，群号形如 g12；一律照抄工具返回值/本提示里的短号，不要自己编。',
  '10) 每轮用户消息里【最近群聊】是发送本条指令之前的最近 20 条群聊（按时间升序，含发送人、消息短号和附件摘要），只是背景语境，不是要执行的任务；【本次群任务指令】里才是本次 @机器人 下达、要你处理的那一条。需要更早或更完整的聊天记录再用 mcp__good-review__search_project_messages / get_message_context 查询。',
].join('\n')

function envString(key, fallback) {
  const value = process.env[key]
  return typeof value === 'string' && value.trim() !== '' ? value.trim() : fallback
}

function goBaseUrl() {
  return envString('HARNESS_HUB_URL', 'http://127.0.0.1:17090').replace(/\/+$/u, '')
}

/** 当前插件是否运行在平台远程沙箱内（注入了会话级 HARNESS_HUB_SESSION_ID，通过轮询拉取平台 Run）。 */
function runningInPlatformSandbox() {
  return envString('HARNESS_HUB_SESSION_ID', '') !== ''
}

function harnessToken() {
  // 平台沙箱内不注入全局 harness_token，而是注入会话级短期令牌 HARNESS_HUB_SESSION_TOKEN。
  return envString('HARNESS_HUB_INTERNAL_TOKEN', '') || envString('HARNESS_HUB_SESSION_TOKEN', '')
}

/** 平台沙箱内换发后的会话令牌缓存文件（容器本地私有文件，进程重启后优先于启动时旧 env 使用）。 */
const ROTATED_TOKEN_FILE = envString('HARNESS_HUB_ROTATED_TOKEN_FILE', '/tmp/.harness_session_token')
let rotatedTokenMem = ''

/** currentSessionToken 返回当前有效的会话令牌：优先用内存已换发的新令牌，其次容器内缓存文件，最后启动时 env。 */
function currentSessionToken() {
  if (!runningInPlatformSandbox()) return harnessToken()
  if (rotatedTokenMem !== '') return rotatedTokenMem
  try {
    if (fs.existsSync(ROTATED_TOKEN_FILE)) {
      const cached = fs.readFileSync(ROTATED_TOKEN_FILE, 'utf8').trim()
      if (cached.startsWith('pst_')) {
        rotatedTokenMem = cached
        return cached
      }
    }
  } catch { /* 读取失败则回退 env */ }
  return harnessToken()
}

/** saveRotatedSessionToken 保存平台在 claim 响应里下发的新令牌。 */
function saveRotatedSessionToken(token) {
  const t = String(token ?? '').trim()
  if (!t.startsWith('pst_')) return
  rotatedTokenMem = t
  try {
    const tmp = `${ROTATED_TOKEN_FILE}.tmp`
    fs.writeFileSync(tmp, t, { mode: 0o600 })
    fs.renameSync(tmp, ROTATED_TOKEN_FILE)
    try { fs.chmodSync(ROTATED_TOKEN_FILE, 0o600) } catch { /* 忽略权限调整失败 */ }
  } catch (error) {
    // 落盘失败只影响插件进程重启后的取 token 顺序，当前内存令牌仍然生效
  }
}

function authorized(req) {
  const token = harnessToken()
  if (token === '') return true
  return req.headers.authorization === `Bearer ${token}`
}

function timeoutSignal(ms) {
  return typeof AbortSignal?.timeout === 'function' ? AbortSignal.timeout(ms) : undefined
}

async function rawGoRequest(path, { method = 'GET', body, signal, token: overrideToken } = {}) {
  const token = overrideToken !== undefined ? overrideToken : currentSessionToken()
  let response
  try {
    response = await fetch(goBaseUrl() + path, {
      method,
      signal,
      headers: {
        'content-type': 'application/json',
        ...(token === '' ? {} : { authorization: `Bearer ${token}` }),
      },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    })
  } catch (error) {
    const aborted = error?.name === 'AbortError' || signal?.aborted === true
    const wrapped = new Error(`good-review 不可达：${error?.cause?.code ?? error?.message ?? error}`)
    wrapped.goTransient = !aborted
    wrapped.goAborted = aborted
    throw wrapped
  }
  const text = await response.text()
  let data
  try {
    data = text === '' ? {} : JSON.parse(text)
  } catch {
    data = { raw: text }
  }
  if (!response.ok) {
    const error = new Error(`Go ${method} ${path} 失败（HTTP ${response.status}）：${data?.error ?? text.slice(0, 200)}`)
    error.goStatus = response.status
    error.goTransient = response.status >= 500 || response.status === 429
    throw error
  }
  return data
}

function readBody(req) {
  return new Promise((resolve, reject) => {
    const chunks = []
    req.on('data', chunk => {
      chunks.push(chunk)
      if (Buffer.concat(chunks).length > 2 * 1024 * 1024) {
        reject(new Error('request body too large'))
        req.destroy()
      }
    })
    req.on('end', () => {
      try {
        const raw = Buffer.concat(chunks).toString('utf8')
        resolve(raw === '' ? {} : JSON.parse(raw))
      } catch (error) {
        reject(new Error(`invalid JSON body: ${error.message}`))
      }
    })
    req.on('error', reject)
  })
}

function sendJson(res, status, payload) {
  const data = JSON.stringify(payload)
  res.writeHead(status, { 'content-type': 'application/json; charset=utf-8' })
  res.end(data)
}

// 模型侧短 ID（计划 5.8）：任务号 = t<tasks.id>（tasks 表自增主键，没有单独业务键）。
function taskRef(task) {
  if (task && Number.isInteger(task.id) && task.id > 0) return `t${task.id}`
  return ''
}

function artifactRef(artifact) {
  if (artifact && Number.isInteger(artifact.id) && artifact.id > 0) return `a${artifact.id}`
  return String(artifact?.artifact_id ?? '')
}

// 给模型看的任务精简投影：只有短号与必要字段，不含 task_id / external_id /
// parent_session_id / source_message_id / workspace_id / group_id 等内部或长字段。
function taskView(task) {
  if (!task || typeof task !== 'object') return null
  const out = {
    id: taskRef(task),
    kind: task.kind ?? 'task',
    status: task.status ?? '',
    title: task.title ?? '',
    doc_name: task.doc_name ?? '',
    plan_version: Number(task.plan_version) || 0,
  }
  if (task.result_summary) out.result_summary = task.result_summary
  if (task.error) out.error = task.error
  if (task.subagent_name) out.subagent_name = task.subagent_name
  let artifacts = []
  if (Array.isArray(task.artifacts)) artifacts = task.artifacts
  else if (typeof task.artifacts === 'string' && task.artifacts.trim() !== '') {
    try { artifacts = JSON.parse(task.artifacts) } catch { artifacts = [] }
  }
  if (artifacts.length > 0) out.artifacts = artifacts.map(artifactView)
  return out
}

function artifactView(artifact) {
  if (!artifact || typeof artifact !== 'object') return null
  return {
    id: artifactRef(artifact),
    doc_name: artifact.doc_name ?? '',
    publish_status: artifact.publish_status ?? '',
    ...(artifact.cloud_url ? { cloud_url: artifact.cloud_url } : {}),
  }
}

// 消息短号 m<id> / 成员短号 u<id>：纯数字按短号补前缀，带前缀原样，其余（平台 ID）原样透传。
function messageRefArg(raw) {
  const value = String(raw ?? '').trim()
  if (value === '') return ''
  if (/^\d+$/u.test(value)) return `m${value}`
  return value
}

function memberRefArg(raw) {
  const value = String(raw ?? '').trim()
  if (value === '') return ''
  if (/^\d+$/u.test(value)) return `u${value}`
  return value
}

function clipRunes(text, max) {
  const chars = Array.from(text)
  return chars.length > max ? `${chars.slice(0, max).join('')}…` : text
}

function formatClock(ts) {
  const seconds = Number(ts)
  if (!Number.isFinite(seconds) || seconds <= 0) return ''
  try {
    return new Intl.DateTimeFormat('zh-CN', {
      hour: '2-digit', minute: '2-digit', hour12: false, timeZone: 'Asia/Shanghai',
    }).format(new Date(seconds * 1000))
  } catch {
    return ''
  }
}

// 把 Go 随 /channel/inbound 带来的前 N 条群聊整理成纯文本上下文，只给 super agent 根会话看。
// 每条一行：[消息短号] 时间 发送人(成员短号)：正文（回复 m<id>；图片/文件摘要）。
function formatRecentMessages(items) {
  if (!Array.isArray(items)) return ''
  const lines = []
  for (const item of items) {
    if (item === null || typeof item !== 'object') continue
    const content = clipRunes(String(item.content ?? '').replace(/\s+/gu, ' ').trim(), 600)
    const ref = String(item.msg_id ?? '').trim()
    const sender = String(item.sender ?? '').trim() || '未知成员'
    const senderRef = String(item.sender_ref ?? '').trim()
    const clock = formatClock(item.ts)
    const head = [
      ref === '' ? '' : `[${ref}]`,
      clock,
      senderRef === '' ? sender : `${sender}(${senderRef})`,
    ].filter(part => part !== '').join(' ')
    const extras = []
    const replyTo = String(item.reply_to ?? '').trim()
    if (replyTo !== '') extras.push(`回复 ${replyTo}`)
    if (Array.isArray(item.attachments)) {
      for (const attachment of item.attachments) {
        if (attachment === null || typeof attachment !== 'object') continue
        const kind = String(attachment.kind ?? '').trim() === 'image' ? '图片' : '文件'
        const detail = [String(attachment.ref ?? '').trim(), String(attachment.name ?? '').trim()]
          .filter(part => part !== '').join(' ')
        if (detail !== '') extras.push(`${kind} ${detail}`)
      }
    }
    const suffix = extras.length > 0 ? `（${extras.join('；')}）` : ''
    // 纯图片/纯文件/空消息也要保留一行，避免最近 20 条被过滤成不足 20 条。
    const body = content !== '' ? content : (extras.length > 0 ? '（无文字）' : '（空消息）')
    lines.push(`${head}：${body}${suffix}`)
  }
  return lines.join('\n')
}

export function apply(ctx) {
  /** `${workspace_id}\0${group_id}` → 映射信息 */
  const byGroup = new Map()
  /** sessionId → 映射信息（供工具按调用 Agent 反查机器人与群） */
  const bySession = new Map()
  /** task_id → { activation, childId } */
  const activations = new Map()
  /** 平台 sessionId → { platformSessionId, harnessSessionId, activeRunId, cwd, textParts }（云 Harness 平台桥接） */
  const platformSessions = new Map()
  /** 平台 dshSessionId → platformSessionId（供 session/event 全局钩子路由） */
  const platformByHarnessId = new Map()
  /** 渠道根会话 dshSessionId → { platformSessionId, runId }（渠道平台模式：根会话首轮结束回写平台 Run 终态） */
  const channelPlatformRuns = new Map()
  /** harness 根会话 session_id → { platformSessionId, lastRunId }：平台沙箱会话绑定（沙箱生命周期内保留，供终态后的汇报轮次上报 reply 事件）。 */
  const channelPlatformSessions = new Map()
  /** task_id → 任务快照（good-review 离线时供工具校验/补发；持久化到 outbox 文件） */
  const taskCache = new Map()
  const sessionCwd = path.resolve(envString('HARNESS_HUB_SESSION_CWD', process.cwd()))
  const outboxPath = envString('HARNESS_HUB_OUTBOX_FILE', path.join(sessionCwd, 'superagent-outbox.json'))
  /** 待补发到 good-review 的写请求（FIFO） */
  let outbox = []
  let goOffline = false
  let mappingsLoaded = false
  let mappingWarned = false
  let flushing = false
  let loopTimer = null
  let platformPollTimer = null
  let platformPolling = false
  let closing = false

  const groupKey = (workspaceId, groupId) => `${workspaceId}\u0000${groupId}`

  function loadLocalState() {
    try {
      if (!fs.existsSync(outboxPath)) return
      const raw = fs.readFileSync(outboxPath, 'utf8')
      if (raw.trim() === '') return
      const parsed = JSON.parse(raw)
      if (Array.isArray(parsed.items)) {
        outbox = parsed.items.filter(item => item && typeof item.path === 'string' && typeof item.method === 'string')
      }
      if (parsed.tasks && typeof parsed.tasks === 'object') {
        for (const [taskId, task] of Object.entries(parsed.tasks)) {
          if (task && typeof task === 'object') taskCache.set(taskId, task)
        }
      }
      if (outbox.length > 0 || taskCache.size > 0) {
        ctx.logger?.info?.(`superagent: 已载入离线队列 ${outbox.length} 条、任务缓存 ${taskCache.size} 条（${outboxPath}）`)
      }
    } catch (error) {
      ctx.logger?.warn?.(`superagent: 读取离线队列失败（${outboxPath}）：${String(error?.message ?? error)}`)
    }
  }

  function persistLocalState() {
    try {
      fs.mkdirSync(path.dirname(outboxPath), { recursive: true })
      const tmp = `${outboxPath}.${process.pid}.tmp`
      fs.writeFileSync(tmp, JSON.stringify({
        version: 1,
        items: outbox,
        tasks: Object.fromEntries(taskCache),
      }), 'utf8')
      fs.renameSync(tmp, outboxPath)
    } catch (error) {
      ctx.logger?.warn?.(`superagent: 写入离线队列失败：${String(error?.message ?? error)}`)
    }
  }

  function rememberTask(task) {
    const ref = taskRef(task)
    if (ref === '') return
    const prev = taskCache.get(ref) ?? {}
    taskCache.set(ref, { ...prev, ...task })
    persistLocalState()
  }

  function cachedTaskFor(taskRefValue, mapping) {
    const cached = taskCache.get(String(taskRefValue ?? '').trim())
    if (cached === undefined) return undefined
    if (cached.workspace_id !== mapping.workspace_id || cached.group_id !== mapping.group_id) return undefined
    return cached
  }

  function isTransientGoError(error) {
    return error?.goTransient === true && error?.goAborted !== true
  }

  // Go 在线、只是本站业务失败（例如 502 = IM 出站地址没配）时，重试这条没有意义，
  // 也不能让它堵住队列：只有连不上 Go（网络错误/超时，没有 goStatus）才算「项目离线待补发」。
  function isGoOfflineError(error) {
    return isTransientGoError(error) && error?.goStatus === undefined
  }

  // 发群消息特有的业务失败：Go 在线但 OneBot 出站失败返回 502，明确报错给模型，
  // 不入离线队列（否则会一直重试并挡住后面的会话映射/任务结果补发）。
  function isSendBusinessFailure(pathName, error) {
    return pathName === '/internal/channel/send' && error?.goStatus === 502
  }

  /** 统一出口：记录 good-review 是否离线；瞬时错误带 goTransient 标记供上层决定是否入队。 */
  async function goRequest(pathName, options) {
    try {
      const data = await rawGoRequest(pathName, options)
      if (goOffline) {
        goOffline = false
        ctx.logger?.info?.('superagent: 已重新连接 good-review')
      }
      return data
    } catch (error) {
      if (error?.goTransient === true) {
        if (!goOffline) {
          ctx.logger?.warn?.(`superagent: 与 good-review 的连接中断，稍后自动重试：${String(error?.message ?? error)}`)
        }
        goOffline = true
      }
      throw error
    }
  }

  function enqueueGoWrite(pathName, method, body, dedupeKey) {
    if (dedupeKey) {
      const existing = outbox.find(item => item.dedupe_key === dedupeKey)
      if (existing !== undefined) {
        existing.path = pathName
        existing.method = method
        existing.body = body
        existing.updated_at = Date.now()
        persistLocalState()
        return
      }
    }
    outbox.push({
      id: randomUUID(),
      path: pathName,
      method,
      body,
      dedupe_key: dedupeKey ?? '',
      created_at: Date.now(),
      attempts: 0,
      last_error: '',
    })
    persistLocalState()
  }

  /**
   * 写请求：能连上就直接发；连接失败/5xx 时暂存 outbox，等 good-review 恢复后按顺序补发。
   * 队列非空时新写入也直接排队，保证同一任务的操作顺序（先同步台账，再追加事件/发群消息）。
   */
  async function goWrite(pathName, { method = 'POST', body, signal, dedupeKey, label } = {}) {
    if (outbox.length > 0) {
      enqueueGoWrite(pathName, method, body, dedupeKey)
      return { data: undefined, queued: true }
    }
    try {
      const data = await goRequest(pathName, { method, body, signal })
      return { data, queued: false }
    } catch (error) {
      if (isSendBusinessFailure(pathName, error)) throw error
      if (isTransientGoError(error) && !signal?.aborted) {
        enqueueGoWrite(pathName, method, body, dedupeKey)
        ctx.logger?.warn?.(`superagent: good-review 离线，已暂存${label ?? pathName}`)
        return { data: undefined, queued: true }
      }
      throw error
    }
  }

  async function flushOutbox() {
    if (flushing || closing || outbox.length === 0) return
    flushing = true
    let sent = 0
    try {
      while (outbox.length > 0 && !closing) {
        const item = outbox[0]
        try {
          const data = await rawGoRequest(item.path, {
            method: item.method || 'POST',
            body: item.body,
            signal: timeoutSignal(15000),
          })
          if (item.path === '/internal/tasks/sync' && data?.task !== undefined) {
            rememberTask(data.task)
          }
          outbox.shift()
          sent += 1
          persistLocalState()
        } catch (error) {
          if (isGoOfflineError(error)) {
            // 连不上 Go：保留队头等恢复，累计尝试次数只用于排查，不做丢弃。
            item.attempts = (item.attempts ?? 0) + 1
            item.last_error = String(error?.message ?? error)
            persistLocalState()
            goOffline = true
            break
          }
          if (isTransientGoError(error)) {
            // Go 在线但返回 5xx/429：连续失败几次后把这条挪到队尾，让后面的结果先补发，
            // 避免一条持续失败的请求永久堵住整个离线队列。
            item.attempts = (item.attempts ?? 0) + 1
            item.last_error = String(error?.message ?? error)
            if (item.attempts >= 3 && outbox.length > 1) {
              outbox.push(outbox.shift())
              ctx.logger?.warn?.(`superagent: 补发 ${item.path} 连续失败 ${item.attempts} 次，移到队尾让后续结果先补发`)
            }
            persistLocalState()
            break
          }
          // 非瞬时错误（400/401/404 等）：重试也不会成功，丢弃这条避免堵住后续结果
          ctx.logger?.warn?.(`superagent: 离线补发失败，丢弃 ${item.path}：${String(error?.message ?? error)}`)
          outbox.shift()
          persistLocalState()
        }
      }
    } finally {
      flushing = false
    }
    if (sent > 0) {
      goOffline = false
      ctx.logger?.info?.(`superagent: 已补发 ${sent} 条离线期间的结果`)
    }
  }

  async function probeAndFlush() {
    if (flushing || closing) return
    try {
      await rawGoRequest('/internal/channel/health', { signal: timeoutSignal(3000) })
    } catch {
      goOffline = true
      return
    }
    if (goOffline) {
      goOffline = false
      ctx.logger?.info?.('superagent: 已重新连接 good-review，开始补发离线期间的队列')
    }
    if (!mappingsLoaded) await restoreMappings()
    await flushOutbox()
  }

  function startBackgroundLoop() {
    if (loopTimer !== null) return
    loopTimer = setInterval(() => {
      if (closing) return
      if (!mappingsLoaded) void restoreMappings()
      if (goOffline || outbox.length > 0) void probeAndFlush()
    }, 2000)
    loopTimer.unref?.()
  }

  function mappingOf(agent) {
    return bySession.get(agent?.id)
  }

  function requireRootMapping(exec) {
    const mapping = mappingOf(exec.agent)
    if (mapping === undefined) {
      throw new Error('该工具只能在 super agent 根会话（群窗口）调用')
    }
    return mapping
  }

  function requireDispatchAllowed(mapping) {
    if (mapping.dispatch_allowed === false) {
      throw new Error('当前发起人没有派活权限（dispatch_admins 不包含该成员）')
    }
  }

  async function groupTask(taskRefValue, mapping, signal) {
    const ref = String(taskRefValue ?? '').trim()
    try {
      const data = await goRequest(`/internal/tasks/get?task_id=${encodeURIComponent(ref)}`, { signal })
      const task = data.task
      if (!task) throw new Error('任务不存在')
      if (task.workspace_id !== mapping.workspace_id || task.group_id !== mapping.group_id) {
        throw new Error('任务不属于当前群，拒绝访问')
      }
      rememberTask(task)
      return task
    } catch (error) {
      if (isTransientGoError(error) && !signal?.aborted) {
        const cached = cachedTaskFor(ref, mapping)
        if (cached !== undefined) return cached
      }
      throw error
    }
  }

  async function sendToChild(mapping, task, text, signal) {
    const subagents = ctx.get('subagents')
    if (subagents === undefined) throw new Error('harness 未加载 subagent 服务')
    const ref = taskRef(task)
    const childId = task.external_id || activations.get(ref)?.childId
    if (!childId) throw new Error('任务没有关联的子代理会话')
    ensureSessionPreset(childId)
    const ws = await ensureMappingWorkspace(mapping)
    if (ws !== undefined) await attachSessionToWorkspace(ws, childId, '子代理会话')
    // 每次续聊都带上任务身份（短号即 MCP scope），冷恢复/旧任务也能通过 MCP 校验。
    const identity = [
      `任务身份：task_id=${ref}; scope=${ref}`,
      '查项目聊天记录用 good-review MCP 的 search_project_messages / get_message_context；群文件、群图片读当前工作区 cwd 下 knowledge/manifest.json（只索引群文件与图片，只读）里的 path 本地读取；项目云文档先用 good-review MCP 的 list_project_docs / search_project_docs（传 scope）查清单，再用本地工具 download_project_doc（传 path）下载到本地 knowledge/docs/ 后按返回路径读取正文；代码仓库用本地工具 pull_project_code 首次克隆到本地 code/（自动配置 git 代理 remote，凭据由服务端注入），之后可直接在 code/ 里用原生 git 命令 fetch/pull/checkout/merge/commit/push（代理仅允许推分支、禁删分支、受保护分支会被拒；令牌过期重新调 pull_project_code 刷新）；远端分支用 list_project_branches 或 git ls-remote origin；push 也可用 push_project_code(branch=分支名)；图片在 manifest.images，若不能直接读本地图片则用 mcp__good-review__view_image（传 scope + image_id）；read_project_doc 与 list/search/read_project_file MCP 仅作快速预览兜底。调用 MCP 时只原样传 scope（即任务号 t<id>），本地工具不传 scope；不要修改 knowledge/ 里的群文件与图片，不要编造资料里没有的内容。',
    ].join('\n')
    await subagents.sendMessage(execAgent(mapping), childId, [{ type: 'text', text: `${text}\n${identity}` }], { signal })
  }

  function execAgent(mapping) {
    const agent = ctx.agents.get(mapping.session_id)
    if (agent === undefined) throw new Error('根会话已不在线，请先在群里 @ 我一次恢复窗口')
    return agent
  }

  async function goSettings(workspaceId, groupId) {
    const settings = await goRequest(
      `/internal/channel/settings?workspace_id=${encodeURIComponent(workspaceId)}&group_id=${encodeURIComponent(groupId)}`,
    )
    return settings
  }

  const ACTIVE_TASK_STATUSES = new Set(['planning', 'plan_review', 'executing', 'querying'])

  /** 本群进行中的任务摘要：让通知到 super agent 的 #修改任务/#开始任务 能按 doc_name 全匹配定位到 task_id。 */
  async function activeTasksSummary(mapping) {
    let tasks = []
    try {
      const qs = new URLSearchParams({ workspace_id: mapping.workspace_id, group_id: mapping.group_id })
      const data = await goRequest(`/internal/tasks/list?${qs.toString()}`)
      tasks = (data.tasks ?? []).filter(task => task && ACTIVE_TASK_STATUSES.has(task.status))
    } catch {
      tasks = [...taskCache.values()].filter(task =>
        task.workspace_id === mapping.workspace_id && task.group_id === mapping.group_id && ACTIVE_TASK_STATUSES.has(task.status))
    }
    if (tasks.length === 0) return '【本群进行中任务】（无）'
    return [
      '【本群进行中任务】',
      ...tasks.slice(-8).map(task =>
        `- task_id=${taskRef(task)} status=${task.status} doc_name=${task.doc_name || '（未定）'} title=${String(task.title ?? '').slice(0, 40)}`),
    ].join('\n')
  }

  function setTitle(agent, mapping) {
    const title = mapping?.workspace_name && mapping?.group_name
      ? `${mapping.workspace_name} @ ${mapping.group_name}`
      : `${mapping?.workspace_id || '群任务'} @ ${mapping?.group_id || ''}`
    try {
      ctx.get('sessionTitle')?.rename?.(agent.session, title)
    } catch {
      // 标题只是展示，失败不影响会话
    }
  }

  function safePathSegment(value, fallback) {
    const cleaned = String(value ?? '').trim().replace(/[^A-Za-z0-9_-]/gu, '_').replace(/^_+|_+$/gu, '').slice(0, 64)
    return cleaned === '' ? fallback : cleaned
  }

  // DSH 侧边栏按 Workspace（目录）给会话分组：每个群窗口（机器人 × 项目 × 群）对应独立目录，
  // 路径与 Go projectworkspace worker 的 WindowDir 对齐：projects/<workspace_id>/<project_id>/<group_ref>/；
  // group_ref 是群短号 g<groups.id>（如 g12），不再用平台长 group_id；缺失时才退回平台群号。
  // 未关联项目的群按 groups/<workspace_id>_<group_ref>/ 兜底。
  function workspaceSpecFor(mapping) {
    const workspaceKey = safePathSegment(mapping?.workspace_id, 'workspace')
    const groupRef = safePathSegment(mapping?.group_ref, '')
    const legacyGroupKey = safePathSegment(mapping?.group_id, 'group')
    const groupKey = groupRef !== '' ? groupRef : legacyGroupKey
    const projectId = String(mapping?.project_id ?? '').trim()
    const projectName = String(mapping?.project_name ?? '').trim()
    if (projectId !== '') {
      const projectKey = safePathSegment(projectId, 'project')
      const groupSuffix = mapping?.group_name ? ` @ ${mapping.group_name}` : ''
      return {
        dir: path.join('projects', workspaceKey, projectKey, groupKey),
        legacyDir: groupKey === legacyGroupKey ? '' : path.join('projects', workspaceKey, projectKey, legacyGroupKey),
        title: `${projectName || projectId}${groupSuffix}`,
      }
    }
    const title = mapping?.workspace_name && mapping?.group_name
      ? `${mapping.workspace_name} @ ${mapping.group_name}`
      : (mapping?.group_name || '未关联项目')
    return {
      dir: path.join('groups', `${workspaceKey}_${groupKey}`),
      legacyDir: groupKey === legacyGroupKey ? '' : path.join('groups', `${workspaceKey}_${legacyGroupKey}`),
      title,
    }
  }

  async function ensureMappingWorkspace(mapping) {
    const registry = ctx.get('workspaceRegistry')
    if (registry === undefined) return undefined
    const spec = workspaceSpecFor(mapping)
    const dir = path.join(sessionCwd, spec.dir)
    try {
      // 旧布局目录段是平台长 group_id；新布局用群短号 g<groups.id>。先整体改名再创建，
      // 避免先建出空的新目录导致旧目录里的 code/output/knowledge 被 worker 当孤儿清理。
      if (spec.legacyDir !== '') {
        const legacyDir = path.join(sessionCwd, spec.legacyDir)
        if (!fs.existsSync(dir) && fs.existsSync(legacyDir)) {
          fs.mkdirSync(path.dirname(dir), { recursive: true })
          fs.renameSync(legacyDir, dir)
          ctx.logger?.info?.(`superagent: 已迁移旧工作区目录到群短号：${legacyDir} → ${dir}`)
        }
      }
      fs.mkdirSync(dir, { recursive: true })
      for (const sub of ['code', 'output', 'knowledge']) {
        fs.mkdirSync(path.join(dir, sub), { recursive: true })
      }
      let ws = await registry.resolveByPath(dir)
      if (ws === undefined) ws = await registry.create(dir, spec.title)
      if (ws.title !== spec.title) await ws.setTitle(spec.title)
      mapping.dsh_workspace_id = String(ws.id ?? '')
      mapping.dsh_workspace_path = ws.path
      return ws
    } catch (error) {
      ctx.logger?.warn?.(`superagent: 准备项目工作区失败（${spec.title} → ${dir}）：${String(error?.message ?? error)}`)
      return undefined
    }
  }

  async function attachSessionToWorkspace(ws, sessionId, label) {
    if (ws === undefined || !sessionId) return false
    try {
      if (Array.isArray(ws.sessionIds) && ws.sessionIds.includes(sessionId)) return true
      await ws.attachSession(sessionId)
      return true
    } catch (error) {
      ctx.logger?.warn?.(`superagent: 会话 ${sessionId} 归入项目分组「${ws.title}」失败（${label}）：${String(error?.message ?? error)}`)
      return false
    }
  }

  async function bindSessionToWorkspace(mapping, sessionId) {
    const ws = await ensureMappingWorkspace(mapping)
    if (ws === undefined) return undefined
    await attachSessionToWorkspace(ws, sessionId, '根会话')
    return ws
  }

  function applySettingsToMapping(mapping, settings, fallbackProjectId = '') {
    if (settings !== null && typeof settings === 'object' && Object.prototype.hasOwnProperty.call(settings, 'project_id')) {
      mapping.project_id = String(settings.project_id || '') || String(fallbackProjectId || '')
      mapping.project_name = String(settings.project_name || '')
      if (settings.project_ref) mapping.project_ref = String(settings.project_ref)
    } else if (fallbackProjectId !== '' && !mapping.project_id) {
      mapping.project_id = String(fallbackProjectId)
    }
    if (typeof settings?.workspace_name === 'string' && settings.workspace_name !== '') {
      mapping.workspace_name = settings.workspace_name
    }
    if (typeof settings?.group_name === 'string' && settings.group_name !== '') {
      mapping.group_name = settings.group_name
    }
    // 短引用（计划 5.8）：模型侧提示词只出现这些短号（MCP 身份 scope 直接用 root_id / task_id）
    for (const key of ['root_id', 'workspace_ref', 'group_ref', 'project_ref']) {
      if (typeof settings?.[key] === 'string' && settings[key] !== '') mapping[key] = settings[key]
    }
  }

  async function resolveDefaultPreset() {
    const presets = ctx.get('agentPresets')
    if (presets === undefined) return undefined
    const requested = envString('HARNESS_HUB_AGENT_PRESET', 'minimal')
    try {
      const resolved = await presets.resolve(requested)
      return resolved?.id ? { service: presets, id: resolved.id } : undefined
    } catch (error) {
      ctx.logger?.warn?.(`superagent: 解析 agent preset ${requested} 失败：${String(error?.message ?? error)}`)
      try {
        const fallback = await presets.resolve()
        return fallback?.id ? { service: presets, id: fallback.id } : undefined
      } catch {
        return undefined
      }
    }
  }

  /**
   * 把本进程里已打开过的会话切到部署配置的沙箱模式（DSH_PERMISSION_MODE）。
   * 已有会话的 sandbox/mode 是创建时持久化下来的：之前按默认 workspace-write 建的
   * 根/子会话即使换了环境变量也仍是 workspace-write（Windows 未提权进程写 ACL 必失败），
   * 所以恢复/续聊时通过 permissionPresets 服务显式切一次（每个会话每进程切一次）。
   */
  const presetApplied = new Set()
  function ensureSessionPreset(sessionId) {
    if (!sessionId || presetApplied.has(sessionId)) return
    const desired = String(process.env.DSH_PERMISSION_MODE ?? '').trim()
    if (desired === '') return
    const presets = ctx.get('permissionPresets')
    if (presets === undefined || typeof presets.setPreset !== 'function') return
    presetApplied.add(sessionId)
    try {
      presets.setPreset({ sessionId, preset: desired })
      ctx.logger?.info?.(`superagent: 会话 ${sessionId} 已切换到权限预设 ${desired}`)
    } catch (error) {
      presetApplied.delete(sessionId)
      ctx.logger?.debug?.(`superagent: 为会话 ${sessionId} 设置权限预设 ${desired} 失败：${String(error?.message ?? error)}`)
    }
  }

  async function ensureRootSession(workspaceId, groupId, projectId, settings = {}, resumeHint = '') {
    const key = groupKey(workspaceId, groupId)
    let mapping = byGroup.get(key)
    // 平台沙箱模式下不读宿主 group_settings.harness_session_id（那是本地 DSH 的映射，容器内 DSH 不认）。
    if (mapping === undefined && !runningInPlatformSandbox() && typeof settings.harness_session_id === 'string' && settings.harness_session_id !== '') {
      mapping = {
        session_id: settings.harness_session_id,
        workspace_id: workspaceId,
        group_id: groupId,
        project_id: projectId ?? '',
        project_name: settings.project_name ?? '',
        workspace_name: settings.workspace_name ?? '',
        group_name: settings.group_name ?? '',
        root_id: '',
        workspace_ref: '',
        group_ref: '',
        project_ref: '',
        requester_id: '',
        requester_name: '',
        requester_ref: '',
        msg_ref: '',
        dispatch_allowed: true,
        source_message_id: '',
      }
      byGroup.set(key, mapping)
      bySession.set(mapping.session_id, mapping)
    }
    if (mapping === undefined) {
      mapping = {
        session_id: '',
        workspace_id: workspaceId,
        group_id: groupId,
        project_id: '',
        project_name: '',
        workspace_name: '',
        group_name: '',
        root_id: '',
        workspace_ref: '',
        group_ref: '',
        project_ref: '',
        requester_id: '',
        requester_name: '',
        requester_ref: '',
        msg_ref: '',
        dispatch_allowed: true,
        source_message_id: '',
      }
    }
    applySettingsToMapping(mapping, settings, projectId ?? '')
    // 平台模式续聊只认平台会话下发的 harness_session_id（runs/claim 返回，随 platform_sessions 持久化）；
    // 本沙箱内 resume 成功则续聊，跨沙箱找不到该 DSH 会话时走下方 catch 新建并在本轮终态事件里回写新的 session_id。
    if (!mapping.session_id && resumeHint !== '') {
      mapping.session_id = resumeHint
      byGroup.set(key, mapping)
      bySession.set(mapping.session_id, mapping)
    }
    if (mapping.session_id) {
      const live = ctx.agents.get(mapping.session_id)
      if (live !== undefined) {
        ensureSessionPreset(mapping.session_id)
        await bindSessionToWorkspace(mapping, mapping.session_id)
        setTitle(live, mapping)
        return mapping
      }
      try {
        const resumed = await ctx.agents.resume({ resumeSessionId: mapping.session_id })
        mapping.handle = resumed
        ensureSessionPreset(mapping.session_id)
        await bindSessionToWorkspace(mapping, mapping.session_id)
        setTitle(resumed.agent, mapping)
        return mapping
      } catch (error) {
        // 根会话丢失（harness 数据被清/换了 machine）：新建并回写 Go。
        ctx.logger?.warn?.(`superagent: resume ${mapping.session_id} 失败，新建根会话：${String(error?.message ?? error)}`)
      }
    }
    const ws = await ensureMappingWorkspace(mapping)
    const cwd = ws?.path || sessionCwd
    const sessionId = `qq-${randomUUID()}`
    const agentOptions = ctx.get('agentDefaultModel')?.currentSelection?.()
    const preset = await resolveDefaultPreset()
    const handle = await ctx.agents.create({
      sessionId,
      meta: { cwd, ...(preset === undefined ? {} : { agentPreset: preset.id }) },
      ...(agentOptions === undefined ? {} : { agentOptions }),
      ...(preset === undefined ? {} : {
        setup: async (agentCtx) => { await preset.service.mount(agentCtx, preset.id) },
      }),
    })
    const previousSessionId = mapping.session_id
    mapping = {
      ...mapping,
      session_id: sessionId,
      workspace_id: workspaceId,
      group_id: groupId,
      handle,
    }
    if (previousSessionId && previousSessionId !== sessionId) bySession.delete(previousSessionId)
    byGroup.set(key, mapping)
    bySession.set(sessionId, mapping)
    ensureSessionPreset(sessionId)
    if (ws !== undefined) await attachSessionToWorkspace(ws, sessionId, '根会话')
    setTitle(handle.agent, mapping)
    if (!runningInPlatformSandbox()) {
      try {
        const saved = await goWrite('/internal/channel/session', {
          body: { workspace_id: workspaceId, group_id: groupId, session_id: sessionId },
          dedupeKey: `session:${workspaceId}:${groupId}`,
          label: '会话映射',
        })
        if (saved.queued) {
          ctx.logger?.warn?.(`superagent: good-review 离线，会话映射已暂存待恢复后回写：${sessionId}`)
        }
      } catch (error) {
        ctx.logger?.warn?.(`superagent: 回写 harness_session_id 失败：${String(error?.message ?? error)}`)
      }
    }
    // 平台模式下 harness_session_id 由 run.completed / run.failed 事件携带回平台会话（platform_sessions），不写宿主群设置。
    return mapping
  }

  async function restoreMappings() {
    // 平台沙箱模式下不恢复宿主群设置的旧 DSH 会话 ID，统一以 claim 下发的平台会话 harness_session_id 为准。
    if (runningInPlatformSandbox()) {
      mappingsLoaded = true
      return
    }
    try {
      const data = await goRequest('/internal/channel/sessions')
      for (const row of data.sessions ?? []) {
        const key = groupKey(row.workspace_id, row.group_id)
        const prev = byGroup.get(key)
        const mapping = {
          ...(prev ?? {}),
          session_id: row.session_id,
          workspace_id: row.workspace_id,
          group_id: row.group_id,
          project_id: row.project_id ?? prev?.project_id ?? '',
          project_name: row.project_name || prev?.project_name || '',
          workspace_name: row.workspace_name || prev?.workspace_name || '',
          group_name: row.group_name || prev?.group_name || '',
          root_id: row.root_id || prev?.root_id || '',
          workspace_ref: row.workspace_ref || prev?.workspace_ref || '',
          group_ref: row.group_ref || prev?.group_ref || '',
          project_ref: row.project_ref || prev?.project_ref || '',
          requester_id: prev?.requester_id ?? '',
          requester_name: prev?.requester_name ?? '',
          requester_ref: prev?.requester_ref ?? '',
          msg_ref: prev?.msg_ref ?? '',
          dispatch_allowed: prev?.dispatch_allowed ?? true,
          source_message_id: prev?.source_message_id ?? '',
        }
        byGroup.set(key, mapping)
        bySession.set(row.session_id, mapping)
        await bindSessionToWorkspace(mapping, row.session_id)
      }
      mappingsLoaded = true
      mappingWarned = false
      ctx.logger?.info?.(`superagent: 已恢复 ${bySession.size} 个群窗口映射`)
    } catch (error) {
      if (!mappingWarned) {
        mappingWarned = true
        ctx.logger?.warn?.(`superagent: 读取 Go 会话映射失败（之后自动重试，不再重复提示）：${String(error?.message ?? error)}`)
      }
    }
  }

  // ---------- 系统提示词 ----------
  // 仅对 super agent 根会话（群窗口）注入静态角色与规则；子代理和其他普通会话不受影响。
  // 规则按会话进入 system prompt 的 admission，不会在每轮 user message 里重复追加。
  ctx.systemPrompt.section({
    name: 'superagent:root-rules',
    order: 100,
    interpolate: false,
    replacement: '以下内容替换先前的 super agent 规则。',
    text: (context) => {
      const sessionId = context?.agent?.id ?? context?.session?.id ?? ''
      return sessionId !== '' && bySession.has(sessionId) ? ROOT_RULES : ''
    },
  })

  // ---------- 工具 ----------
  ctx.tools.register(defineTool({
    name: 'send_group_message',
    description: '把一条消息发回当前群（只允许 super agent 根会话调用；子代理不能直接发群）。',
    parameters: {
      text: { type: 'string', required: true, description: '要发到群里的文本' },
      reply_to: { type: 'string', description: '可选：引用的消息号，如 m1024；省略默认引用本轮原消息' },
      mention: { type: 'string', description: '可选：@ 谁。requester = 本轮发起人（默认，可省略）；none = 不 @；或成员号如 u45' },
    },
    output: { schema: { type: 'string' }, render: (_args, value) => [{ type: 'text', text: value }] },
    async execute(args, exec) {
      const mapping = requireRootMapping(exec)
      // 省略 reply_to 默认引用本轮原消息；省略 mention 默认 @ 本轮发起人（模型不用抄任何平台 ID）。
      const replyTo = String(args.reply_to ?? '').trim() === ''
        ? (mapping.msg_ref || mapping.source_message_id || '')
        : messageRefArg(args.reply_to)
      const mentionRaw = String(args.mention ?? '').trim()
      let mentionRef = ''
      if (mentionRaw === '' || mentionRaw.toLowerCase() === 'requester') {
        mentionRef = mapping.requester_ref || ''
      } else if (mentionRaw.toLowerCase() === 'none') {
        // 不 @ 任何人
      } else {
        mentionRef = memberRefArg(mentionRaw)
      }
      return await deliverReply({ text: args.text, replyTo, mention: mentionRef }, mapping, exec.signal, '群消息')
    },
  }), {})

  ctx.tools.register(defineTool({
    name: 'dispatch_task',
    description: '启动一个子代理先出计划（不等待结果；完成后 harness 自动通知根会话）。返回任务号（如 t12）。',
    parameters: {
      title: { type: 'string', required: true, description: '任务标题' },
      brief: { type: 'string', required: true, description: '任务说明/要求' },
    },
    output: { schema: { type: 'string' }, render: (_args, value) => [{ type: 'text', text: value }] },
    async execute(args, exec) {
      const mapping = requireRootMapping(exec)
      requireDispatchAllowed(mapping)
      const subagents = ctx.get('subagents')
      if (subagents === undefined) throw new Error('harness 未加载 subagent 服务')
      const sub = subagents
      // 1) 先在 Go 建任务（按来源幂等）拿到短号 t<id> 与 mcp_scope；Go 不可达时直接失败，不离线排队新建任务。
      let created
      try {
        created = await goRequest('/internal/tasks/sync', {
          method: 'POST',
          body: {
            kind: 'task',
            project_id: mapping.project_id || '',
            workspace_id: mapping.workspace_id,
            group_id: mapping.group_id,
            source_message_id: mapping.source_message_id || '',
            requester_id: Number(mapping.requester_id) || 0,
            requester_name: mapping.requester_name || '',
            title: args.title,
            brief: args.brief,
            status: 'planning',
            parent_session_id: mapping.session_id,
          },
          signal: exec.signal,
        })
      } catch (error) {
        throw new Error(`任务服务暂时不可用，无法创建任务：${String(error?.message ?? error)}`)
      }
      const task = created?.task
      if (!task || !(Number(task.id) > 0)) throw new Error('创建任务失败：good-review 未返回任务')
      const ref = taskRef(task)
      rememberTask(task)
      // 2) 用短号与 scope 组装子代理 prompt（childId 仍是内部 UUID，只写 tasks.external_id，不进 prompt）。
      const subagentId = randomUUID()
      const promptText = [
        '你是项目群任务子代理，当前阶段只出计划（不执行、不写产物文件）。',
        `任务身份：task_id=${ref}; scope=${ref}`,
        `任务标题：${args.title}`,
        `任务说明：${args.brief}`,
        '查项目聊天记录用 good-review MCP 的 search_project_messages（可按关键词/群/时间检索并分页）/ get_message_context；群文件、图片读当前工作区 cwd 下 knowledge/manifest.json（只索引群文件与图片，只读）里的 path 本地读取；项目云文档先用 good-review MCP 的 list_project_docs / search_project_docs（传 scope）查清单，再用本地工具 download_project_doc（传 path）下载到本地 knowledge/docs/ 后按返回路径读取；代码仓库用本地工具 pull_project_code 首次克隆到本地 code/（自动配置 git 代理 remote，凭据由服务端注入），之后可直接在 code/ 里用原生 git 命令 fetch/pull/checkout/merge/commit/push（代理仅允许推分支、禁删分支、受保护分支会被拒；令牌过期重新调 pull_project_code 刷新）；远端分支用 list_project_branches 或 git ls-remote origin；push 也可用 push_project_code(branch=分支名)；图片在 manifest.images，若不能直接读本地图片则用 mcp__good-review__view_image（传 scope + image_id）；read_project_doc 与 list/search/read_project_file MCP 仅作快速预览兜底。调用 MCP 时只原样传 scope（即任务号 t<id>），本地工具不传 scope；不要修改 knowledge/ 里的群文件与图片，禁止编造。',
        '最后只输出计划文本，计划里必须写明唯一的产物文档名 doc_name（如 文档a.md）。',
      ].join('\n')
      let activation
      try {
        activation = await sub.startActivation({
          provider: 'spawn',
          label: args.title.slice(0, 40),
          childId: subagentId,
          prompt: [{ type: 'text', text: promptText }],
          parent: exec.agent,
          delivery: 'parent',
          maxDepth: 1,
          signal: exec.signal,
        })
      } catch (error) {
        // 起子代理失败：把刚建的任务置 failed，避免留下一条永远 planning 的孤儿任务。
        try {
          await goRequest('/internal/tasks/sync', {
            method: 'POST',
            body: { task_id: ref, status: 'failed', error: String(error?.message ?? error).slice(0, 500), ended_at: Math.floor(Date.now() / 1000) },
            signal: exec.signal,
          })
        } catch {
          // 失败回写失败不掩盖原始错误
        }
        throw error
      }
      activations.set(ref, { activation, childId: activation.childId })
      ensureSessionPreset(activation.childId)
      const childWorkspace = await ensureMappingWorkspace(mapping)
      if (childWorkspace !== undefined) await attachSessionToWorkspace(childWorkspace, activation.childId, '子代理会话')
      // 3) 回填子代理会话 id 与名字。
      const synced = await goWrite('/internal/tasks/sync', {
        method: 'POST',
        body: { task_id: ref, external_id: activation.childId, subagent_name: activation.name },
        signal: exec.signal,
        label: '任务台账同步',
      })
      if (synced.data?.task !== undefined) rememberTask(synced.data.task)
      return `已派发子代理 ${activation.name}，task_id=${ref}${synced.queued ? '（good-review 离线，台账已暂存待恢复后同步）' : ''}`
    },
  }), {})

  ctx.tools.register(defineTool({
    name: 'dispatch_query',
    description: '#项目查询 专用：启动一次性只读查询子代理（kind=project_query，status=querying）读本项目资料回答问题；完成后报告会回到本会话，由你汇总发群。',
    parameters: {
      question: { type: 'string', required: true, description: '群成员在 #项目查询 后面的原始问题' },
    },
    output: { schema: { type: 'string' }, render: (_args, value) => [{ type: 'text', text: value }] },
    async execute(args, exec) {
      const mapping = requireRootMapping(exec)
      // #项目查询 对群成员开放（只读查询，不看 dispatch_admins 派活权限）。
      const subagents = ctx.get('subagents')
      if (subagents === undefined) throw new Error('harness 未加载 subagent 服务')
      const sub = subagents
      const question = String(args.question ?? '').trim()
      if (question === '') throw new Error('question 必填')
      // 同一入站消息只对应一条任务（Go 的 tasks 按来源唯一）：先建任务（按来源幂等），
      // 拿到已有任务（已有 external_id 或已到终态）就说明这条消息已经派发过，不再起新子代理。
      let created
      try {
        created = await goRequest('/internal/tasks/sync', {
          method: 'POST',
          body: {
            kind: 'project_query',
            project_id: mapping.project_id || '',
            workspace_id: mapping.workspace_id,
            group_id: mapping.group_id,
            source_message_id: mapping.source_message_id || '',
            requester_id: Number(mapping.requester_id) || 0,
            requester_name: mapping.requester_name || '',
            title: question.slice(0, 80),
            brief: question,
            status: 'querying',
            parent_session_id: mapping.session_id,
          },
          signal: exec.signal,
        })
      } catch (error) {
        throw new Error(`任务服务暂时不可用，无法创建查询任务：${String(error?.message ?? error)}`)
      }
      const task = created?.task
      if (!task || !(Number(task.id) > 0)) throw new Error('创建查询任务失败：good-review 未返回任务')
      const ref = taskRef(task)
      rememberTask(task)
      if (task.external_id || activations.has(ref) || ['succeeded', 'failed', 'cancelled'].includes(task.status)) {
        const reason = task.error ? `；失败原因：${String(task.error).slice(0, 200)}` : ''
        return `该入站消息已发起过项目查询（task_id=${ref}，status=${task.status}${reason}），不重复派发子代理。请直接用 send_group_message 把当前状态/结果/失败原因告诉群里，不要再次调用 dispatch_query。`
      }
      const subagentId = randomUUID()
      const promptText = [
        '你是本群的只读项目查询子代理，只回答这一次查询，不进入计划/评审流程，不写产物、不修改任何任务或配置。',
        `任务身份：task_id=${ref}; scope=${ref}`,
        `群成员的问题：${question}`,
        '查项目资料时：本项目群聊历史用 good-review MCP 只读工具 mcp__good-review__search_project_messages / get_message_context（可用关键词/群/时间筛选与分页）；群文件、图片读当前工作区 cwd 下 knowledge/manifest.json（只索引群文件与图片，只读）里的 path 本地读取；项目云文档先用 mcp__good-review__list_project_docs / search_project_docs（传 scope）查清单，再用本地工具 download_project_doc（传 path）下载到本地 knowledge/docs/ 后按返回路径读取；代码仓库用本地工具 pull_project_code 克隆到本地 code/ 后只读查看（本查询子代理只读，禁止修改代码、commit 或 push；远端分支可只读查 list_project_branches 或 git ls-remote origin）；图片在 manifest.images，若不能直接读本地图片则用 mcp__good-review__view_image（传 scope + image_id）；read_project_doc 与 list/search/read_project_file MCP 仅作快速预览兜底。调用 MCP 时只原样传 scope（任务号 t<id>），本地工具不传 scope，不要修改 knowledge/ 目录，禁止编造。',
        '不要写文件、不要改任务、不要发送群消息。若问题需要查看本机实时状态（如正在运行的程序/进程数）：直接用 pwsh 工具执行只读命令，例如 `Get-Process | Select-Object -ExpandProperty Name | Sort-Object -Unique` 或 `(Get-Process).Count`。不要用 cua_run_code 里的 child_process/exec 调用系统命令——PTC 环境禁止创建子进程，会全部失败、白费轮次。禁止任何修改操作。',
        '最后只输出一份可直接发到群里的中文最终回答：先给结论，再列依据/来源；不要把思考过程、英文草稿或工具排查过程写进正文；查不到就如实说明查不到，禁止编造。',
      ].join('\n')
      let activation
      try {
        activation = await sub.startActivation({
          provider: 'spawn',
          label: `项目查询：${question.slice(0, 24)}`,
          childId: subagentId,
          prompt: [{ type: 'text', text: promptText }],
          parent: exec.agent,
          delivery: 'parent',
          maxDepth: 1,
          signal: exec.signal,
        })
      } catch (error) {
        try {
          await goRequest('/internal/tasks/sync', {
            method: 'POST',
            body: { task_id: ref, status: 'failed', error: String(error?.message ?? error).slice(0, 500), ended_at: Math.floor(Date.now() / 1000) },
            signal: exec.signal,
          })
        } catch {
          // 失败回写失败不掩盖原始错误
        }
        throw error
      }
      activations.set(ref, { activation, childId: activation.childId })
      ensureSessionPreset(activation.childId)
      const childWorkspace = await ensureMappingWorkspace(mapping)
      if (childWorkspace !== undefined) await attachSessionToWorkspace(childWorkspace, activation.childId, '查询子代理')
      const synced = await goWrite('/internal/tasks/sync', {
        method: 'POST',
        body: { task_id: ref, external_id: activation.childId, subagent_name: activation.name },
        signal: exec.signal,
        label: '查询台账同步',
      })
      if (synced.data?.task !== undefined) rememberTask(synced.data.task)
      // 查询子代理结束时由插件直接回写任务状态（查询任务不要求管理员权限，不能让根会话代调 update_task）。
      if (activation.result !== undefined && typeof activation.result.then === 'function') activation.result.then(async result => {
        const ok = result?.stopReason === 'completed'
        const text = (result?.output ?? [])
          .filter(part => part?.type === 'text' && typeof part.text === 'string' && part.text.trim() !== '')
          .map(part => part.text.trim())
          .join('\n\n')
          .trim()
        try {
          const finished = await goWrite('/internal/tasks/sync', {
            method: 'POST',
            body: {
              task_id: ref,
              status: ok ? 'succeeded' : 'failed',
              result_summary: text.slice(0, 4000),
              ...(ok ? {} : { error: String(result?.diagnostic ?? `stopReason=${result?.stopReason ?? ''}`).slice(0, 500) }),
              ended_at: Math.floor(Date.now() / 1000),
            },
            label: '查询结果同步',
          })
          if (finished.data?.task !== undefined) rememberTask(finished.data.task)
        } catch (error) {
          ctx.logger?.warn?.(`superagent: 查询任务 ${ref} 结果回写失败：${String(error?.message ?? error)}`)
        }
      }).catch(error => {
        ctx.logger?.warn?.(`superagent: 查询任务 ${ref} 结束回调异常：${String(error?.message ?? error)}`)
      })
      return `已启动只读查询子代理（task_id=${ref}，status=querying）。报告返回后会通知你；请直接把报告与来源用 send_group_message 发到群里，不要调用 update_task${synced.queued ? '（good-review 离线，台账已暂存待恢复后同步）' : ''}`
    },
  }), {})

  ctx.tools.register(defineTool({
    name: 'list_tasks',
    description: '列出本群当前任务（按状态可筛选）。',
    parameters: {
      status: { type: 'string', description: '可选：planning/plan_review/executing/succeeded/failed/cancelled/querying' },
    },
    output: { schema: { type: 'string' }, render: (_args, value) => [{ type: 'text', text: value }] },
    async execute(args, exec) {
      const mapping = requireRootMapping(exec)
      const qs = new URLSearchParams({ workspace_id: mapping.workspace_id, group_id: mapping.group_id })
      if (args.status) qs.set('status', args.status)
      try {
        const data = await goRequest(`/internal/tasks/list?${qs.toString()}`, { signal: exec.signal })
        for (const task of data.tasks ?? []) rememberTask(task)
        return JSON.stringify((data.tasks ?? []).map(taskView))
      } catch (error) {
        if (!isTransientGoError(error) || exec.signal?.aborted) throw error
        const local = [...taskCache.values()].filter(task =>
          task.workspace_id === mapping.workspace_id &&
          task.group_id === mapping.group_id &&
          (!args.status || task.status === args.status))
        return JSON.stringify(local.map(taskView))
      }
    },
  }), {})

  ctx.tools.register(defineTool({
    name: 'get_task',
    description: '读取一个任务的详情（状态、doc_name、产物链接）。task_id 传任务号，如 t12。',
    parameters: {
      task_id: { type: 'string', required: true, description: '任务号，如 t12' },
    },
    output: { schema: { type: 'string' }, render: (_args, value) => [{ type: 'text', text: value }] },
    async execute(args, exec) {
      const mapping = requireRootMapping(exec)
      const task = await groupTask(args.task_id, mapping, exec.signal)
      try {
        const data = await goRequest(`/internal/tasks/get?task_id=${encodeURIComponent(args.task_id)}`, { signal: exec.signal })
        return JSON.stringify({ task: taskView(task), artifacts: (data.artifacts ?? []).map(artifactView) })
      } catch (error) {
        if (isTransientGoError(error) && !exec.signal?.aborted) {
          return JSON.stringify({ task: taskView(task), artifacts: [], offline: true })
        }
        throw error
      }
    },
  }), {})

  ctx.tools.register(defineTool({
    name: 'update_task',
    description: '更新本群任务台账：写入计划正文、产物文档名 doc_name、状态与结果摘要。子代理完成计划后由根会话调用（status=plan_review 时 doc_name 必填）。',
    parameters: {
      task_id: { type: 'string', required: true },
      status: { type: 'string', description: '可选：plan_review / executing / succeeded / failed / cancelled' },
      plan: { type: 'string', description: '计划正文' },
      doc_name: { type: 'string', description: '产物文档名（逐字符保存）' },
      result_summary: { type: 'string', description: '结果摘要' },
      error: { type: 'string', description: '失败原因' },
    },
    output: { schema: { type: 'string' }, render: (_args, value) => [{ type: 'text', text: value }] },
    async execute(args, exec) {
      const mapping = requireRootMapping(exec)
      requireDispatchAllowed(mapping)
      let task
      try {
        task = await groupTask(args.task_id, mapping, exec.signal)
      } catch (error) {
        // good-review 离线且本地任务缓存缺失：允许用参数直接落暂存异步（项目恢复后补发）
        if (isTransientGoError(error) && !exec.signal?.aborted) {
          task = {
            id: Number.parseInt(String(args.task_id).replace(/^[tT]/u, ''), 10) || 0,
            workspace_id: mapping.workspace_id,
            group_id: mapping.group_id,
            project_id: mapping.project_id || '',
            plan_version: 0,
            doc_name: '',
          }
        } else {
          throw error
        }
      }
      if (args.status !== undefined && args.status !== '' && !['plan_review', 'executing', 'succeeded', 'failed', 'cancelled'].includes(args.status)) {
        throw new Error(`不支持的状态：${args.status}`)
      }
      if (args.status === 'plan_review' && !((args.doc_name ?? task.doc_name ?? '').trim() !== '')) {
        throw new Error('计划评审前必须提供 doc_name')
      }
      const body = {
        task_id: taskRef(task),
        workspace_id: mapping.workspace_id,
        group_id: mapping.group_id,
        ...(args.status ? { status: args.status } : {}),
        ...(args.plan ? { plan: args.plan } : {}),
        ...(args.doc_name ? { doc_name: args.doc_name } : {}),
        ...(args.result_summary ? { result_summary: args.result_summary } : {}),
        ...(args.error ? { error: args.error } : {}),
      }
      if (args.status === 'succeeded' || args.status === 'failed' || args.status === 'cancelled') {
        body.ended_at = Math.floor(Date.now() / 1000)
      }
      if (args.status === 'plan_review' && args.plan !== undefined) {
        body.plan_version = (Number(task.plan_version) || 0) + 1
      }
      const synced = await goWrite('/internal/tasks/sync', {
        method: 'POST',
        body,
        signal: exec.signal,
        label: '任务台账同步',
      })
      const syncedTask = synced.data?.task ?? { ...task, ...body }
      rememberTask(syncedTask)
      const eventRes = await goWrite('/internal/tasks/event', {
        method: 'POST',
        body: {
          task_id: taskRef(task),
          kind: 'plan_updated',
          detail: JSON.stringify({ status: syncedTask?.status, doc_name: syncedTask?.doc_name }),
        },
        signal: exec.signal,
        label: '任务事件',
      })
      const suffix = synced.queued || eventRes.queued ? '（good-review 离线，已暂存待恢复后同步）' : ''
      return `已更新任务 ${taskRef(task)}：status=${syncedTask?.status ?? ''} doc_name=${syncedTask?.doc_name ?? ''}${suffix}`
    },
  }), {})

  ctx.tools.register(defineTool({
    name: 'revise_task',
    description: '把群里的修改意见交给同一个任务子代理（仍处于计划模式）；doc_name 必须与任务记录完全一致。',
    parameters: {
      task_id: { type: 'string', required: true },
      doc_name: { type: 'string', required: true, description: '必须与任务计划声明的产物文档名逐字符一致' },
      feedback: { type: 'string', required: true },
    },
    output: { schema: { type: 'string' }, render: (_args, value) => [{ type: 'text', text: value }] },
    async execute(args, exec) {
      const mapping = requireRootMapping(exec)
      requireDispatchAllowed(mapping)
      const task = await groupTask(args.task_id, mapping, exec.signal)
      if (task.doc_name !== args.doc_name) throw new Error(`doc_name 不匹配：任务声明为 ${task.doc_name || '（空）'}`)
      if (task.status !== 'plan_review') throw new Error(`任务状态是 ${task.status}，不在计划评审中`)
      await sendToChild(mapping, task, `修改意见（doc_name=${args.doc_name}）：${args.feedback}`, exec.signal)
      await goWrite('/internal/tasks/event', {
        method: 'POST',
        body: { task_id: taskRef(task), kind: 'revision_requested', detail: JSON.stringify({ doc_name: args.doc_name }) },
        signal: exec.signal,
        label: '任务事件',
      })
      return `已把修改意见转给子代理 ${task.subagent_name || '子代理'}`
    },
  }), {})

  ctx.tools.register(defineTool({
    name: 'approve_task',
    description: '批准执行：仅在 doc_name 与任务记录完全一致时，把任务翻到 executing 并通知同一子代理正式开始执行。',
    parameters: {
      task_id: { type: 'string', required: true },
      doc_name: { type: 'string', required: true },
    },
    output: { schema: { type: 'string' }, render: (_args, value) => [{ type: 'text', text: value }] },
    async execute(args, exec) {
      const mapping = requireRootMapping(exec)
      requireDispatchAllowed(mapping)
      const task = await groupTask(args.task_id, mapping, exec.signal)
      if (task.doc_name !== args.doc_name) throw new Error(`doc_name 不匹配：任务声明为 ${task.doc_name || '（空）'}`)
      if (task.status !== 'plan_review') throw new Error(`任务状态是 ${task.status}，不能开工`)
      const now = Math.floor(Date.now() / 1000)
      const approved = await goWrite('/internal/tasks/sync', {
        method: 'POST',
        body: {
          task_id: taskRef(task),
          status: 'executing',
          approved_by: Number(mapping.requester_id) || 0,
          approved_at: now,
          started_at: now,
        },
        signal: exec.signal,
        label: '任务台账同步',
      })
      if (approved.data?.task !== undefined) rememberTask(approved.data.task)
      await sendToChild(mapping, task, `计划已批准，正式执行文档 ${args.doc_name}；写出的产物文件名必须严格等于 ${args.doc_name}，不得改名、加后缀或另起别名。`, exec.signal)
      await goWrite('/internal/tasks/event', {
        method: 'POST',
        body: { task_id: taskRef(task), kind: 'approved', detail: JSON.stringify({ doc_name: args.doc_name }) },
        signal: exec.signal,
        label: '任务事件',
      })
      return `已批准任务 ${taskRef(task)}，通知子代理执行 ${args.doc_name}`
    },
  }), {})

  ctx.tools.register(defineTool({
    name: 'cancel_task',
    description: '取消一个任务（停止对应子代理），doc_name 传入时必须与任务记录一致。',
    parameters: {
      task_id: { type: 'string', required: true },
      doc_name: { type: 'string', description: '可选：校验用' },
    },
    output: { schema: { type: 'string' }, render: (_args, value) => [{ type: 'text', text: value }] },
    async execute(args, exec) {
      const mapping = requireRootMapping(exec)
      requireDispatchAllowed(mapping)
      const task = await groupTask(args.task_id, mapping, exec.signal)
      if (args.doc_name !== undefined && task.doc_name !== args.doc_name) {
        throw new Error(`doc_name 不匹配：任务声明为 ${task.doc_name || '（空）'}`)
      }
      const record = activations.get(taskRef(task))
      if (record !== undefined) {
        await record.activation.dispose()
        activations.delete(taskRef(task))
      } else {
        const subagents = ctx.get('subagents')
        if (subagents?.interrupt !== undefined && task.external_id) {
          try {
            await subagents.interrupt(task.external_id, { kind: 'user' })
          } catch {
            // 子代理不在线时忽略，只回写台账状态
          }
        }
      }
      const synced = await goWrite('/internal/tasks/sync', {
        method: 'POST',
        body: { task_id: taskRef(task), status: 'cancelled', ended_at: Math.floor(Date.now() / 1000) },
        signal: exec.signal,
        label: '任务取消同步',
      })
      if (synced.data?.task !== undefined) rememberTask(synced.data.task)
      return `已取消任务 ${taskRef(task)}`
    },
  }), {})

  // ---------- 按需拉取云文档与代码仓库（本地工具，在 harness 本机落盘，兼容本地与跨机云 harness） ----------

  const pullLocks = new Map()
  function withPullLock(key, fn) {
    const prev = pullLocks.get(key) || Promise.resolve()
    const next = prev.catch(() => undefined).then(fn)
    // 队列尾部吞掉 rejection（仅用于串行排队），错误只通过 next 返回给本次调用方，避免 unhandledRejection。
    const tail = next.catch(() => undefined)
    pullLocks.set(key, tail)
    tail.then(() => {
      if (pullLocks.get(key) === tail) pullLocks.delete(key)
    })
    return next
  }

  function toPosixPath(p) {
    return String(p).replace(/\\/gu, '/')
  }

  function assertInsideDir(rootDir, targetPath) {
    const rootAbs = path.resolve(rootDir)
    const targetAbs = path.resolve(targetPath)
    const rel = path.relative(rootAbs, targetAbs)
    if (rel === '' || rel === '..' || rel.startsWith('..' + path.sep) || path.isAbsolute(rel)) {
      throw new Error(`目标路径越界，拒绝写入：${targetPath}`)
    }
    return targetAbs
  }

  function writeFileAtomicLocal(targetPath, data) {
    const dir = path.dirname(targetPath)
    fs.mkdirSync(dir, { recursive: true })
    // 拒绝跟随符号链接写出目录
    try {
      if (fs.lstatSync(targetPath).isSymbolicLink()) throw new Error(`目标文件是符号链接，拒绝覆盖：${targetPath}`)
    } catch (err) {
      if (err?.code !== 'ENOENT') throw err
    }
    const tmp = path.join(dir, `.pull-${process.pid}-${randomUUID()}.tmp`)
    try {
      fs.writeFileSync(tmp, data)
      try {
        fs.renameSync(tmp, targetPath)
      } catch {
        fs.rmSync(targetPath, { force: true })
        fs.renameSync(tmp, targetPath)
      }
    } finally {
      try { fs.rmSync(tmp, { force: true }) } catch { /* ignore */ }
    }
  }

  function sha256BufferHex(buf) {
    return createHash('sha256').update(buf).digest('hex')
  }

  // resolveCallerPullContext 从调用工具的执行上下文反查当前会话 scope 与群窗口工作目录（根会话与子代理通用）。
  async function resolveCallerPullContext(exec) {
    const candidateIds = [
      exec?.sessionId, exec?.agent?.id, exec?.agent?.sessionId, exec?.agent?.session?.id,
    ].map(v => String(v ?? '').trim()).filter(Boolean)

    // 1) 根会话：bySession 直接命中（session_id = agent id）
    for (const id of candidateIds) {
      const m = bySession.get(id)
      if (m !== undefined) {
        const scope = String(m.root_id ?? '').trim()
        if (scope === '') throw new Error('当前群窗口根会话缺少 root_id（r<id>），无法校验知识范围')
        const ws = await ensureMappingWorkspace(m)
        const windowDir = ws?.path || path.join(sessionCwd, workspaceSpecFor(m).dir)
        return { scope, windowDir, workspaceId: String(m.workspace_id ?? ''), groupId: String(m.group_id ?? '') }
      }
    }

    // 2) 子代理：按 childId 匹配 activations（内存）或持久化 taskCache.external_id
    let foundRef = ''
    let foundTask = null
    for (const [ref, info] of activations.entries()) {
      if (info && candidateIds.includes(String(info.childId))) {
        foundRef = ref
        break
      }
    }
    if (foundRef === '') {
      for (const [ref, task] of taskCache.entries()) {
        if (task && task.external_id && candidateIds.includes(String(task.external_id))) {
          foundRef = ref
          foundTask = task
          break
        }
      }
    }
    if (foundRef === '') {
      throw new Error('无法识别当前调用会话的知识身份（既非已映射群根会话，也非本插件派生的子代理会话）')
    }
    const refKey = foundRef
    const scope = refKey.startsWith('t') ? refKey : taskRef(foundTask || { id: Number(refKey.slice(1)) })
    const task = foundTask || taskCache.get(refKey) || {}
    let workspaceId = String(task.workspace_id ?? '')
    let groupId = String(task.group_id ?? '')
    let projectId = String(task.project_id ?? '')

    // 复用同群根会话 mapping（含 group_ref 群短号、project_id 等），保证窗口目录完全一致
    let rootMapping
    for (const m of bySession.values()) {
      if (groupId !== '' && m.group_id === groupId && (workspaceId === '' || m.workspace_id === workspaceId)) {
        rootMapping = m
        break
      }
    }
    // 若缓存里没有 task 详情，向 Go 查一次拿 workspace_id / group_id
    if (rootMapping === undefined && (workspaceId === '' || groupId === '')) {
      const data = await goRequest(`/internal/tasks/get?task_id=${encodeURIComponent(scope)}`, { signal: exec?.signal })
      const t = data?.task || {}
      workspaceId = String(t.workspace_id || '')
      groupId = String(t.group_id || '')
      projectId = String(t.project_id || projectId || '')
      for (const m of bySession.values()) {
        if (m.workspace_id === workspaceId && m.group_id === groupId) {
          rootMapping = m
          break
        }
      }
    }

    if (rootMapping !== undefined) {
      const ws = await ensureMappingWorkspace(rootMapping)
      const windowDir = ws?.path || path.join(sessionCwd, workspaceSpecFor(rootMapping).dir)
      return { scope, windowDir, workspaceId: String(rootMapping.workspace_id || workspaceId), groupId: String(rootMapping.group_id || groupId) }
    }
    if (workspaceId === '' || groupId === '') throw new Error('子代理所属群窗口信息不完整，无法定位工作目录')
    const dirSpec = workspaceSpecFor({ workspace_id: workspaceId, project_id: projectId, group_id: groupId })
    const dir = path.join(sessionCwd, dirSpec.dir)
    fs.mkdirSync(dir, { recursive: true })
    return { scope, windowDir: dir, workspaceId, groupId }
  }

  ctx.tools.register(defineTool({
    name: 'download_project_doc',
    description: '把项目云对象存储文档（OSS/MinIO）按相对路径下载到当前工作目录 knowledge/docs/ 下。先调 MCP list_project_docs / search_project_docs 查清单，把返回的 path 传给本工具；下载完成后按返回的本地 path 用本地文件工具读取。身份由系统自动校验，不需要也不接受 scope。',
    parameters: {
      path: { type: 'string', required: true, description: '文档根目录内的相对路径，如 guide/intro.md（来自 list_project_docs / search_project_docs 返回的 path）' },
      refresh: { type: 'boolean', description: '可选：true 强制覆盖本地文件；默认 false（本地已有且内容完全一致时直接复用）' },
    },
    output: { schema: { type: 'string' }, render: (_args, value) => [{ type: 'text', text: value }] },
    async execute(args, exec) {
      const info = await resolveCallerPullContext(exec)
      const relPath = String(args.path ?? '').trim()
      if (relPath === '' || relPath.includes('\\') || relPath.startsWith('/')) {
        throw new Error('path 必须是 list_project_docs / search_project_docs 返回的相对路径，不能以 / 开头或含反斜杠')
      }
      const docsRoot = path.resolve(info.windowDir, 'knowledge', 'docs')
      const dest = assertInsideDir(docsRoot, path.resolve(docsRoot, relPath))
      return await withPullLock(`doc:${dest}`, async () => {
        const token = harnessToken()
        let response
        try {
          response = await fetch(`${goBaseUrl()}/internal/knowledge/doc/download`, {
            method: 'POST',
            headers: {
              'content-type': 'application/json',
              ...(token === '' ? {} : { authorization: `Bearer ${token}` }),
            },
            body: JSON.stringify({ scope: info.scope, path: relPath }),
            signal: exec?.signal,
          })
        } catch (err) {
          throw new Error(`连接 good-review 下载接口失败：${err?.message ?? String(err)}`)
        }
        if (!response.ok) {
          let msg = `HTTP ${response.status}`
          try {
            const data = await response.json()
            if (data?.error) msg = String(data.error)
          } catch { /* ignore non-json */ }
          throw new Error(`下载云文档失败：${msg}`)
        }
        const buf = Buffer.from(await response.arrayBuffer())
        const sha = sha256BufferHex(buf)
        let localSha = ''
        try {
          if (fs.statSync(dest).isFile()) localSha = sha256BufferHex(fs.readFileSync(dest))
        } catch { /* 不存在则写 */ }
        const changed = localSha !== sha
        if (changed) writeFileAtomicLocal(dest, buf)
        const relOut = toPosixPath(path.relative(info.windowDir, dest))
        return JSON.stringify({
          ok: true,
          path: relOut,
          abs_path: dest,
          size: buf.length,
          sha256: sha,
          changed,
          message: changed ? '已下载到当前工作目录，请用本地文件工具按 path 读取' : '本地已有相同内容副本，可直接用本地文件工具按 path 读取',
        })
      })
    },
  }), {})

  ctx.tools.register(defineTool({
    name: 'download_group_file',
    description: '按需下载群文件或群图片（来自 knowledge/manifest.json 的 files / images 条目）到当前群窗口目录。用于远程沙箱等本地没有预同步群文件副本的环境：先读 knowledge/manifest.json 取 path（knowledge/files/... 或 knowledge/images/...），传给本工具下载，再用本地文件工具读取。身份由系统自动校验，不需要也不接受 scope。',
    parameters: {
      path: { type: 'string', required: true, description: 'manifest.json 条目里的相对 path，形如 knowledge/files/f1_xxx.md 或 knowledge/images/i1_xxx.png' },
      refresh: { type: 'boolean', description: '可选：true 强制重新下载覆盖本地文件；默认 false（本地已有文件直接复用）' },
    },
    output: { schema: { type: 'string' }, render: (_args, value) => [{ type: 'text', text: value }] },
    async execute(args, exec) {
      const info = await resolveCallerPullContext(exec)
      const relPath = String(args.path ?? '').trim()
      if (relPath === '' || relPath.includes('\\') || relPath.startsWith('/') || relPath.includes('..')) {
        throw new Error('path 必须是 knowledge/manifest.json 中的相对 path（knowledge/files/... 或 knowledge/images/...）')
      }
      if (!relPath.startsWith('knowledge/files/') && !relPath.startsWith('knowledge/images/')) {
        throw new Error('仅支持下载 knowledge/files/ 或 knowledge/images/ 下的资料，请使用 manifest.json 中的 path')
      }
      const dest = assertInsideDir(info.windowDir, path.resolve(info.windowDir, relPath))
      if (info.workspaceId === '' || info.groupId === '') {
        throw new Error('无法确定当前群窗口的 workspace_id / group_id')
      }
      if (args.refresh !== true) {
        try {
          const st = fs.statSync(dest)
          if (st.isFile()) {
            return JSON.stringify({
              ok: true,
              path: toPosixPath(path.relative(info.windowDir, dest)),
              abs_path: dest,
              size: st.size,
              changed: false,
              message: '本地已有副本，可直接用本地文件工具按 path 读取（如需更新传 refresh=true）',
            })
          }
        } catch { /* 本地不存在则拉取 */ }
      }
      const qs = new URLSearchParams({ workspace_id: info.workspaceId, group_id: info.groupId, path: relPath })
      let response
      try {
        response = await fetch(`${goBaseUrl()}/internal/knowledge/group-file?${qs.toString()}`, {
          method: 'GET',
          headers: { ...(harnessToken() === '' ? {} : { authorization: `Bearer ${harnessToken()}` }) },
          signal: exec?.signal,
        })
      } catch (err) {
        throw new Error(`连接 good-review 群资料下载接口失败：${err?.message ?? String(err)}`)
      }
      if (!response.ok) {
        let msg = `HTTP ${response.status}`
        try {
          const data = await response.json()
          if (data?.error) msg = String(data.error)
        } catch { /* ignore non-json */ }
        throw new Error(`下载群文件/图片失败：${msg}`)
      }
      const buf = Buffer.from(await response.arrayBuffer())
      writeFileAtomicLocal(dest, buf)
      return JSON.stringify({
        ok: true,
        path: toPosixPath(path.relative(info.windowDir, dest)),
        abs_path: dest,
        size: buf.length,
        changed: true,
        message: '已下载到当前群窗口目录，请用本地文件工具按 path 读取',
      })
    },
  }), {})

  function runLocalToolCommand(cmd, args, { cwd, timeoutMs = 30000, signal, allowExitCodes = null }) {
    return new Promise((resolve, reject) => {
      execFile(cmd, args, { cwd, windowsHide: true, timeout: timeoutMs, maxBuffer: 16 * 1024 * 1024, ...(signal ? { signal } : {}) }, (error, stdout, stderr) => {
        if (error) {
          const code = typeof error.code === 'number' ? error.code : null
          if (allowExitCodes !== null && code !== null && allowExitCodes.includes(code)) {
            resolve({ code, stdout: String(stdout || ''), stderr: String(stderr || '') })
            return
          }
          reject(new Error(`${cmd} ${args[0] || ''} 失败：${String(stderr || error.message || '').trim().slice(-600)}`))
          return
        }
        resolve({ code: 0, stdout: String(stdout || ''), stderr: String(stderr || '') })
      })
    })
  }

  function localGitOk(codeDir, args, exec) {
    return new Promise(resolve => {
      execFile('git', args, { cwd: codeDir, windowsHide: true, timeout: 60000, ...(exec?.signal ? { signal: exec.signal } : {}) }, (err) => resolve(!err))
    })
  }

  async function localGit(codeDir, args, exec, allowExitCodes = null, timeoutMs = 60000) {
    const r = await runLocalToolCommand('git', args, { cwd: codeDir, timeoutMs, signal: exec?.signal, allowExitCodes })
    return r.stdout.trim()
  }

  function rmDirQuiet(p) {
    try { fs.rmSync(p, { recursive: true, force: true }) } catch { /* ignore */ }
  }

  function redactGitSecrets(text, secrets) {
    let out = String(text ?? '')
    for (const sec of secrets) {
      if (sec && String(sec).length >= 4) out = out.split(String(sec)).join('***')
    }
    return out.trim().slice(-800)
  }

  function parseProxyURLSecrets(rawUrl) {
    const secrets = []
    try {
      const u = new URL(rawUrl)
      secrets.push(rawUrl, u.password)
      if (u.username && u.password) secrets.push(`${u.username}:${u.password}`)
    } catch { /* ignore */ }
    return secrets.filter(Boolean)
  }

  // getProxyRepoURL 向 Go 取带短期令牌的 git 代理 remote 地址（令牌绑定 scope+项目+过期时间，不是真实仓库凭据）。
  async function getProxyRepoURL(info, exec) {
    const data = await goRequest('/internal/knowledge/repo/proxy-url', {
      method: 'POST',
      body: { scope: info.scope },
      signal: exec?.signal,
    })
    const url = String(data?.url || '').trim()
    if (url === '') throw new Error('服务端未返回 git 代理地址（请确认项目已配置代码仓库）')
    return { url, branch: String(data?.branch || '').trim(), expiresAt: Number(data?.expires_at || 0) }
  }

  async function ensureProxyRemote(codeDir, proxyUrl, exec) {
    const secrets = parseProxyURLSecrets(proxyUrl)
    const hasOrigin = await localGitOk(codeDir, ['remote', 'get-url', 'origin'], exec)
    try {
      if (hasOrigin) await localGit(codeDir, ['remote', 'set-url', 'origin', proxyUrl], exec)
      else await localGit(codeDir, ['remote', 'add', 'origin', proxyUrl], exec)
    } catch (err) {
      throw new Error(`配置 git 代理 remote 失败：${redactGitSecrets(err.message, secrets)}`)
    }
    // 机器未配置全局 git 身份时兜底 bot 身份，保证 AI 可直接 git commit。
    const email = await localGit(codeDir, ['config', '--get', 'user.email'], exec, [1]).catch(() => '')
    if (email === '') await localGit(codeDir, ['config', 'user.email', 'good-review-bot@localhost'], exec)
    const name = await localGit(codeDir, ['config', '--get', 'user.name'], exec, [1]).catch(() => '')
    if (name === '') await localGit(codeDir, ['config', 'user.name', 'good-review-bot'], exec)
    return secrets
  }

  async function cloneViaProxy(proxyUrl, codeDir, branch, exec) {
    const secrets = parseProxyURLSecrets(proxyUrl)
    const parent = path.dirname(codeDir)
    fs.mkdirSync(parent, { recursive: true })
    const staging = path.join(parent, `.code-clone-${randomUUID()}`)
    const oldDir = path.join(parent, `.code-old-${randomUUID()}`)
    const args = ['clone']
    if (branch) args.push('--branch', branch)
    args.push('--', proxyUrl, staging)
    try {
      try {
        await localGit(parent, args, exec, null, 300000)
      } catch (err) {
        throw new Error(`克隆代码仓库失败：${redactGitSecrets(err.message, secrets)}`)
      }
      await ensureProxyRemote(staging, proxyUrl, exec)
      let swappedOld = false
      if (fs.existsSync(codeDir)) {
        fs.renameSync(codeDir, oldDir)
        swappedOld = true
      }
      try {
        fs.renameSync(staging, codeDir)
      } catch (err) {
        if (swappedOld && !fs.existsSync(codeDir)) fs.renameSync(oldDir, codeDir)
        throw err
      }
      rmDirQuiet(oldDir)
    } finally {
      rmDirQuiet(staging)
    }
  }

  async function branchSummary(codeDir, exec) {
    const branch = await localGit(codeDir, ['rev-parse', '--abbrev-ref', 'HEAD'], exec)
    const commit = await localGit(codeDir, ['rev-parse', 'HEAD'], exec)
    const out = await localGit(codeDir, ['branch', '--format=%(refname:short)'], exec)
    const localBranches = out ? out.split('\n').map(s => s.trim()).filter(Boolean) : []
    return { branch, commit, local_branches: localBranches }
  }

  ctx.tools.register(defineTool({
    name: 'list_project_branches',
    description: '查询当前项目代码仓库在远端有哪些分支及默认分支（由服务端持项目凭据 ls-remote 查询，模型拿不到凭据）。code/ 已克隆后也可直接在本地运行 git ls-remote origin / git branch -r 查看。切换/拉取分支用 pull_project_code(branch=分支名) 或本地 git checkout。',
    parameters: {},
    output: { schema: { type: 'string' }, render: (_args, value) => [{ type: 'text', text: value }] },
    async execute(args, exec) {
      const info = await resolveCallerPullContext(exec)
      const data = await goRequest('/internal/knowledge/repo/branches', {
        method: 'POST',
        body: { scope: info.scope },
        signal: exec?.signal,
      })
      return JSON.stringify(data)
    },
  }), {})

  ctx.tools.register(defineTool({
    name: 'pull_project_code',
    description: '首次把项目代码仓库通过 git 代理克隆到当前工作目录 code/，或刷新 code/ 的代理 remote 令牌并按需 fetch/切分支。代理 remote 配好后，沙箱内可直接用原生 git 命令（git fetch / git pull / git checkout / git merge / git push 等），真实凭据由服务端代理注入、不经过模型。本地已有目标分支时本工具只做本地 checkout 不联网；未提交改动默认受保护（需先 commit 或传 force=true）。',
    parameters: {
      branch: { type: 'string', description: '可选：要拉取并切换到的目标分支名（默认用项目配置的 repo_ref 或远端默认分支）' },
      extra_branches: { type: 'array', items: { type: 'string' }, description: '可选：额外一起 fetch 到本地仓库的分支名列表（不切过去），方便本地 merge 或后续 git checkout' },
      refresh: { type: 'boolean', description: '可选：true 强制经代理 fetch 远端最新并更新当前分支；默认 false（本地已有仓库时只刷新代理 remote 令牌、不联网，除非指定了尚未拉取的分支）' },
      force: { type: 'boolean', description: '可选：true 允许覆盖未提交的本地修改；默认 false（有未提交改动需要远端拉取覆盖时会拒绝并提示先 commit）' },
    },
    output: { schema: { type: 'string' }, render: (_args, value) => [{ type: 'text', text: value }] },
    async execute(args, exec) {
      const info = await resolveCallerPullContext(exec)
      const codeDir = assertInsideDir(info.windowDir, path.join(info.windowDir, 'code'))
      return await withPullLock(`code:${codeDir}`, async () => {
        const proxy = await getProxyRepoURL(info, exec)
        const secrets = parseProxyURLSecrets(proxy.url)
        const isGit = fs.existsSync(path.join(codeDir, '.git'))
        const reqBranch = String(args.branch || '').trim()
        const extraBranches = Array.isArray(args.extra_branches) ? args.extra_branches.map(v => String(v || '').trim()).filter(Boolean) : []
        const wantBranch = reqBranch || proxy.branch || ''

        if (!isGit) {
          if (fs.existsSync(codeDir)) {
            let entries = []
            try { entries = fs.readdirSync(codeDir) } catch { entries = [] }
            if (entries.length > 0 && args.force !== true) {
              throw new Error('code/ 目录已存在非 git 文件；如确认覆盖请传 force=true')
            }
          }
          await cloneViaProxy(proxy.url, codeDir, wantBranch, exec)
          if (extraBranches.length > 0) {
            try {
              await localGit(codeDir, ['fetch', 'origin', ...extraBranches], exec, null, 300000)
            } catch (err) {
              throw new Error(`拉取附加分支失败：${redactGitSecrets(err.message, secrets)}`)
            }
          }
          const summary = await branchSummary(codeDir, exec)
          return JSON.stringify({
            ok: true, path: 'code', abs_path: codeDir, ...summary, updated: true, from_cache: false, proxy_remote: true,
            message: `已通过 git 代理克隆到本地 code/（当前分支 ${summary.branch}）。后续可直接在 code/ 里用原生 git 命令 fetch/pull/checkout/merge/push；推送受代理策略约束（仅分支、禁删分支、受保护分支可能拒绝）`,
          })
        }

        // 已有仓库：先刷新代理 remote（代理令牌会过期，重新生成并写回 origin）
        await ensureProxyRemote(codeDir, proxy.url, exec)
        const summary0 = await branchSummary(codeDir, exec)

        if (args.refresh !== true && reqBranch === '' && extraBranches.length === 0) {
          return JSON.stringify({
            ok: true, path: 'code', abs_path: codeDir, ...summary0, updated: false, from_cache: true, proxy_remote: true,
            message: 'code/ 已有本地仓库，git 代理 remote 已刷新令牌，未改动本地文件；可直接用原生 git 命令 fetch/pull/push；需要立即同步远端可传 refresh=true 或直接 git pull',
          })
        }

        // 仅本地切分支（不联网）：目标分支已在本地
        if (reqBranch !== '' && !reqBranch.startsWith('-') && args.refresh !== true && extraBranches.length === 0) {
          const localExists = await localGitOk(codeDir, ['show-ref', '--verify', '--quiet', `refs/heads/${reqBranch}`], exec)
          if (localExists) {
            try {
              await localGit(codeDir, ['checkout', reqBranch], exec)
              const s2 = await branchSummary(codeDir, exec)
              return JSON.stringify({
                ok: true, path: 'code', abs_path: codeDir, ...s2, updated: false, from_cache: true, proxy_remote: true,
                message: `目标分支 ${reqBranch} 已在本地，已直接切换（未联网拉取）`,
              })
            } catch (err) {
              throw new Error(`本地切换分支 ${reqBranch} 失败（可能有未提交冲突）：${redactGitSecrets(err.message, secrets)}`)
            }
          }
        }

        const dirty = await localGit(codeDir, ['status', '--porcelain', '--untracked-files=no'], exec)
        if (dirty !== '' && args.force !== true) {
          throw new Error('code/ 存在未提交的本地修改，拒绝直接覆盖；请先 git commit（或 git stash）保留修改，或确认放弃修改后传 force=true')
        }
        if (dirty !== '' && args.force === true) {
          await localGit(codeDir, ['reset', '--hard', 'HEAD'], exec)
        }

        try {
          if (extraBranches.length > 0) {
            await localGit(codeDir, ['fetch', 'origin', '--prune', ...extraBranches], exec, null, 300000)
          } else {
            await localGit(codeDir, ['fetch', 'origin', '--prune'], exec, null, 300000)
          }
        } catch (err) {
          throw new Error(`git fetch 经代理失败：${redactGitSecrets(err.message, secrets)}`)
        }

        const target = reqBranch || summary0.branch
        if (target && target !== 'HEAD' && !target.startsWith('-')) {
          const localExists = await localGitOk(codeDir, ['show-ref', '--verify', '--quiet', `refs/heads/${target}`], exec)
          const remoteExists = await localGitOk(codeDir, ['show-ref', '--verify', '--quiet', `refs/remotes/origin/${target}`], exec)
          if (remoteExists) {
            if (localExists) {
              await localGit(codeDir, ['checkout', target], exec)
              try {
                await localGit(codeDir, ['merge', '--ff-only', `origin/${target}`], exec)
              } catch {
                if (args.force === true) await localGit(codeDir, ['reset', '--hard', `origin/${target}`], exec)
                else throw new Error(`本地分支 ${target} 与远端已分叉，无法快进；请手动合并，或传 force=true 强制重置到远端`)
              }
            } else {
              await localGit(codeDir, ['checkout', '-b', target, '--track', `origin/${target}`], exec)
            }
          } else if (localExists) {
            await localGit(codeDir, ['checkout', target], exec)
          } else if (reqBranch !== '') {
            throw new Error(`远端不存在分支 ${reqBranch}；可用 list_project_branches 查看远端分支`)
          }
        }
        const summary = await branchSummary(codeDir, exec)
        return JSON.stringify({
          ok: true, path: 'code', abs_path: codeDir, ...summary, updated: true, from_cache: false, proxy_remote: true,
          message: `已通过 git 代理同步远端并切到分支 ${summary.branch}；可直接用原生 git 命令继续操作`,
        })
      })
    },
  }), {})

  ctx.tools.register(defineTool({
    name: 'push_project_code',
    description: '把本地 code/ 中指定分支的新提交经 git 代理推送到远端（凭据由服务端注入，模型拿不到真实凭据；非强推）。等价于在 code/ 里直接执行 git push origin <branch>（代理已配置为 origin，也可直接原生 git push）。若远端有新提交导致非快进被拒绝或分支受保护，先 git pull/合并或换分支再推。',
    parameters: {
      branch: { type: 'string', required: true, description: '要推送到远端的分支名，如 feat/login；该分支必须已在本地 code/ 中并包含要推送的新提交' },
    },
    output: { schema: { type: 'string' }, render: (_args, value) => [{ type: 'text', text: value }] },
    async execute(args, exec) {
      const info = await resolveCallerPullContext(exec)
      const branch = String(args.branch || '').trim()
      if (branch === '' || branch.startsWith('-')) throw new Error('branch 必填且须为合法分支名')
      const codeDir = assertInsideDir(info.windowDir, path.join(info.windowDir, 'code'))
      if (!fs.existsSync(path.join(codeDir, '.git'))) {
        throw new Error('本地 code/ 还没有代码仓库，请先调用 pull_project_code 拉取代码')
      }
      return await withPullLock(`code-push:${codeDir}`, async () => {
        const proxy = await getProxyRepoURL(info, exec)
        const secrets = parseProxyURLSecrets(proxy.url)
        await ensureProxyRemote(codeDir, proxy.url, exec)
        const hasBranch = await localGitOk(codeDir, ['show-ref', '--verify', '--quiet', `refs/heads/${branch}`], exec)
        if (!hasBranch) throw new Error(`本地 code/ 中不存在分支 ${branch}，请先用 git branch/checkout 建好并提交后再推送`)
        try {
          await localGit(codeDir, ['push', 'origin', branch], exec, null, 300000)
        } catch (err) {
          const msg = redactGitSecrets(err.message, secrets)
          if (/rejected|non-fast-forward|fetch first/i.test(msg)) {
            throw new Error(`推送分支 ${branch} 被远端拒绝（可能非快进或分支受保护）：${msg}；请先 git pull/合并后再推`)
          }
          throw new Error(`推送分支 ${branch} 失败：${msg}`)
        }
        const commit = await localGit(codeDir, ['rev-parse', `refs/heads/${branch}`], exec)
        return JSON.stringify({
          ok: true,
          branch,
          commit,
          pushed: true,
          message: `分支 ${branch} 已通过 git 代理推送到远端（非强推）`,
        })
      })
    },
  }), {})

  // ---------- HTTP 入口 ----------
  const port = Number.parseInt(envString('HARNESS_HUB_PLUGIN_PORT', '19300'), 10) || 19300
  const pluginBuild = envString('HARNESS_HUB_PLUGIN_BUILD', '')
  /** 沙箱按需模式下，把当前群的最新资料索引（群文件/群图片清单）拉到窗口目录 knowledge/manifest.json。 */
  async function syncGroupManifestForSandbox(mapping) {
    const wsId = String(mapping.workspace_id ?? '').trim()
    const groupId = String(mapping.group_id ?? '').trim()
    if (wsId === '' || groupId === '') return
    const qs = new URLSearchParams({ workspace_id: wsId, group_id: groupId })
    const data = await goRequest(`/internal/knowledge/group-manifest?${qs.toString()}`)
    const ws = await ensureMappingWorkspace(mapping)
    const windowDir = ws?.path || path.join(sessionCwd, workspaceSpecFor(mapping).dir)
    writeFileAtomicLocal(path.join(windowDir, 'knowledge', 'manifest.json'), JSON.stringify(data, null, 2) + '\n')
  }

  /**
   * 通用渠道任务投递入口：HTTP /channel/inbound 与平台轮询（kind=channel_task）共用。
   * 按渠道名分发到具体渠道适配器；当前已接入 qq。
   */
  async function handleChannelInboundBody(body, platformRun = null, channel = '', resumeHint = '') {
    const channelName = String(channel || body?.channel || '').trim()
    if (channelName === 'qq') {
      return await handleQQChannelInboundBody(body, platformRun, resumeHint)
    }
    return { status: 400, body: { accepted: false, error: `不支持的渠道：${channelName || '(空)'}` } }
  }

  /** QQ 渠道群任务投递处理：由通用 /channel/inbound 与平台轮询（kind=channel_task, channel=qq）分发而来。 */
  async function handleQQChannelInboundBody(body, platformRun = null, resumeHint = '') {
    const workspaceId = String(body.workspace_id ?? '').trim()
    const groupId = String(body.group_id ?? '').trim()
    const text = String(body.text ?? '').trim()
    if (workspaceId === '' || groupId === '' || text === '') {
      return { status: 400, body: { accepted: false, error: 'workspace_id、group_id、text 必填' } }
    }
    // 拉一次群配置/项目映射；映射信息同时用于工具与子代理上下文。
    let settings = {}
    try {
      settings = await goSettings(workspaceId, groupId)
    } catch (error) {
      ctx.logger?.warn?.(`superagent: 读取群配置失败：${String(error?.message ?? error)}`)
    }
    const fallbackProjectId = String(body.project_id ?? '').trim()
    const mapping = await ensureRootSession(workspaceId, groupId, fallbackProjectId, settings, resumeHint)
    applySettingsToMapping(mapping, settings, fallbackProjectId)
    if (mapping.session_id) await bindSessionToWorkspace(mapping, mapping.session_id)
    if (body.dispatch_allowed !== undefined) mapping.dispatch_allowed = Boolean(body.dispatch_allowed)
    mapping.requester_id = Number(body.requester_id ?? mapping.requester_id ?? 0) || 0
    mapping.requester_name = String(body.requester_name ?? mapping.requester_name ?? '')
    mapping.requester_ref = String(body.requester_ref ?? '')
    mapping.msg_ref = String(body.msg_ref ?? '')
    mapping.source_message_id = String(body.source_message_id ?? '')
    for (const key of ['root_id', 'workspace_ref', 'group_ref', 'project_ref']) {
      if (typeof body[key] === 'string' && body[key] !== '') mapping[key] = body[key]
    }
    const agent = ctx.agents.get(mapping.session_id)
    if (agent === undefined) {
      return { status: 500, body: { accepted: false, error: '根会话不可用' } }
    }
    if (platformRun !== null) {
      const existing = channelPlatformRuns.get(mapping.session_id)
      if (existing !== undefined && existing.runId !== platformRun.runId) {
        return { status: 409, body: { accepted: false, error: '群根会话上一轮平台任务尚未结束' } }
      }
      try {
        await syncGroupManifestForSandbox(mapping)
      } catch (error) {
        ctx.logger?.warn?.(`superagent: 同步群资料索引到沙箱失败（不阻断任务）：${String(error?.message ?? error)}`)
      }
      // 先登记映射再 followup：避免极快结束的 turn 在映射建立前触发 turn/end 漏报平台 Run 终态。
      channelPlatformRuns.set(mapping.session_id, {
        platformSessionId: platformRun.platformSessionId,
        runId: platformRun.runId,
      })
      channelPlatformSessions.set(mapping.session_id, {
        platformSessionId: platformRun.platformSessionId,
        lastRunId: platformRun.runId,
      })
    }
    setTitle(agent, mapping)
    const taskSummary = await activeTasksSummary(mapping)
    // 模型侧提示词只用短号（计划 5.8）：本地表自增 id，长 ID 不进上下文；scope 就是根会话号 r<id>。
    const identityLine = [
      `scope=${mapping.root_id || ''}`,
      `root_id=${mapping.root_id || ''}`,
      `workspace_id=${mapping.workspace_ref || workspaceId}`,
      `group_id=${mapping.group_ref || groupId}`,
      `project_id=${mapping.project_ref || mapping.project_id || ''}`,
    ].join('; ')
    const requesterRef = mapping.requester_ref ? `（${mapping.requester_ref}）` : ''
    const recentChat = formatRecentMessages(body.recent_messages)
    const recentCount = recentChat === '' ? 0 : recentChat.split('\n').length
    const command = String(body.command ?? '').trim()
    const currentRef = String(mapping.msg_ref ?? '').trim()
    const currentSender = String(mapping.requester_name ?? '').trim() || '未知成员'
    const currentSenderRef = String(mapping.requester_ref ?? '').trim()
    const currentHead = [
      currentRef === '' ? '' : `[${currentRef}]`,
      formatClock(body.source_ts),
      currentSenderRef === '' ? currentSender : `${currentSender}(${currentSenderRef})`,
    ].filter(part => part !== '').join(' ')
    const currentInstruction = `${currentHead}：${[command, text].filter(Boolean).join(' ')}`
    // 静态角色与规则已由系统提示词注入（superagent:root-rules），每轮只发动态上下文和群友正文。
    const promptText = [
      taskSummary,
      '',
      `【会话身份】${identityLine}`,
      '',
      `【群任务指令】command=${command}; task_enabled=${settings.task_enabled ?? true}`,
      `发起人：${body.requester_name ?? ''}${requesterRef} dispatch_allowed=${mapping.dispatch_allowed}`,
      `原消息 msg_id=${mapping.msg_ref || ''}`,
      ...(recentCount === 0 ? [] : [
        '',
        `【最近群聊（本条指令之前的最近 ${recentCount} 条，按时间升序）】`,
        recentChat,
      ]),
      '',
      '【本次群任务指令（@机器人 下达，本次要处理的就是这一条；上方【最近群聊】只是背景上下文）】',
      currentInstruction,
      '【本次群任务指令结束】',
    ].join('\n')
    try {
      agent.followup(createUserMessage({
        content: [{ type: 'text', text: promptText }],
        source: { kind: 'user' },
      }))
    } catch (error) {
      if (platformRun !== null) channelPlatformRuns.delete(mapping.session_id)
      throw error
    }
    return { status: 200, body: { accepted: true, session_id: mapping.session_id } }
  }

  // 平台 Run 投递共用处理：HTTP /platform/inbound 推送与 HARNESS_HUB_POLL 轮询领取共用。
  async function handlePlatformInboundBody(body) {
    const runId = String(body.run_id ?? '').trim()
    const platformSessionId = String(body.session_id ?? '').trim()
    const prompt = String(body.prompt ?? '').trim()
    if (runId === '' || platformSessionId === '' || prompt === '') {
      return { status: 400, body: { accepted: false, error: 'run_id、session_id、prompt 必填' } }
    }
    let entry = platformSessions.get(platformSessionId)
    if (entry === undefined) {
      entry = { platformSessionId, harnessSessionId: String(body.harness_session_id ?? '').trim(), activeRunId: '', cwd: sessionCwd, textParts: [] }
    }
    if (typeof body.harness_session_id === 'string' && body.harness_session_id.trim() !== '') {
      entry.harnessSessionId = body.harness_session_id.trim()
    }
    if (typeof body.cwd === 'string' && body.cwd.trim() !== '') entry.cwd = path.resolve(body.cwd.trim())
    if (entry.activeRunId !== '') {
      return { status: 409, body: { accepted: false, error: '平台会话上一轮尚未结束' } }
    }
    try {
      const { agent, id: harnessSessionId } = await ensurePlatformAgent(entry)
      entry.harnessSessionId = harnessSessionId
      platformSessions.set(platformSessionId, entry)
      platformByHarnessId.set(harnessSessionId, platformSessionId)
      entry.activeRunId = runId
      entry.textParts = []
      agent.followup(createUserMessage({
        content: [{ type: 'text', text: prompt }],
        source: { kind: 'user' },
      }))
      return { status: 200, body: { accepted: true, harness_session_id: harnessSessionId } }
    } catch (error) {
      entry.activeRunId = ''
      throw error
    }
  }

  // 沙箱轮询模式：沙箱只需出站访问控制面即可领取 Run，无需暴露入站端口。
  async function pollOnePlatformRun() {
    if (closing || platformPolling) return
    const platformSessionId = envString('HARNESS_HUB_SESSION_ID', '')
    if (platformSessionId === '') return
    platformPolling = true
    try {
      const data = await rawGoRequest('/internal/platform/runs/claim', {
        method: 'POST',
        body: { session_id: platformSessionId },
        token: currentSessionToken(),
        signal: timeoutSignal(10000),
      })
      if (data?.session_token) saveRotatedSessionToken(data.session_token)
      if (data?.claimed && data?.run_id) {
        try {
          if (data.kind === 'channel_task') {
            const inputObj = data.input && typeof data.input === 'object' ? data.input : {}
            const channel = String(inputObj.channel ?? '').trim()
            const channelBody = inputObj.channel_payload && typeof inputObj.channel_payload === 'object'
              ? inputObj.channel_payload
              : {}
            const out = await handleChannelInboundBody(
              channelBody,
              { platformSessionId, runId: data.run_id },
              channel,
              String(data.harness_session_id ?? '').trim(),
            )
            if (out.status !== 200) {
              await goWrite('/internal/platform/events', {
                body: {
                  session_id: platformSessionId, run_id: data.run_id,
                  type: 'run.failed', error: out.body?.error ?? '渠道任务投递失败',
                },
                label: '渠道平台任务领取投递失败',
              }).catch(() => {})
            }
            return
          }
          const out = await handlePlatformInboundBody({
            run_id: data.run_id,
            session_id: data.session_id || platformSessionId,
            harness_session_id: data.harness_session_id || '',
            prompt: data.prompt,
            cwd: data.cwd,
          })
          if (out.status !== 200) {
            void goWrite('/internal/platform/events', {
              body: {
                session_id: platformSessionId, run_id: data.run_id,
                type: 'run.failed', error: out.body?.error ?? 'Run 投递失败',
              },
              label: '平台领取投递失败',
            }).catch(() => {})
          }
        } catch (error) {
          void goWrite('/internal/platform/events', {
            body: {
              session_id: platformSessionId, run_id: data.run_id,
              type: 'run.failed', error: String(error?.message ?? error),
            },
            label: '平台领取异常',
          }).catch(() => {})
        }
      }
    } catch (error) {
      ctx.logger?.debug?.(`superagent: 平台 Run 轮询暂未成功：${String(error?.message ?? error)}`)
    } finally {
      platformPolling = false
    }
  }

  const server = http.createServer(async (req, res) => {
    try {
      const url = new URL(req.url ?? '/', 'http://127.0.0.1')
      if (req.method === 'GET' && url.pathname === '/channel/health') {
        sendJson(res, 200, {
          ok: true,
          plugin: name,
          build: pluginBuild,
          sandbox: envString('DSH_PERMISSION_MODE', ''),
          queued: outbox.length,
          sessions: [...bySession.values()].map(item => ({
            session_id: item.session_id,
            workspace_id: item.workspace_id,
            group_id: item.group_id,
            project_id: item.project_id,
          })),
        })
        return
      }
      if (!authorized(req)) {
        sendJson(res, 401, { error: 'unauthorized' })
        return
      }
      if (req.method === 'POST' && url.pathname === '/channel/shutdown') {
        // 供手动重启脚本（scripts/start_harness.ps1 -Restart）停掉当前实例后再更新插件并拉起。
        sendJson(res, 200, { ok: true, shuttingDown: true, build: pluginBuild })
        setTimeout(() => process.exit(0), 100)
        return
      }
      if (req.method === 'POST' && url.pathname === '/channel/inbound') {
        const body = await readBody(req)
        const out = await handleChannelInboundBody(body)
        sendJson(res, out.status, out.body)
        return
      }
      if (req.method === 'POST' && url.pathname === '/channel/cancel') {
        const body = await readBody(req)
        const taskId = String(body.task_id ?? '').trim()
        const record = activations.get(taskId)
        if (record !== undefined) {
          await record.activation.dispose()
          activations.delete(taskId)
        }
        if (taskId !== '') {
          try {
            await goWrite('/internal/tasks/sync', {
              method: 'POST',
              body: { task_id: taskId, status: 'cancelled' },
              label: '任务取消同步',
            })
          } catch {
            // 台账回写失败不阻塞取消
          }
        }
        sendJson(res, 200, { ok: true })
        return
      }
      if (req.method === 'POST' && url.pathname === '/platform/inbound') {
        const body = await readBody(req)
        const out = await handlePlatformInboundBody(body)
        sendJson(res, out.status, out.body)
        return
      }
      if (req.method === 'POST' && url.pathname === '/platform/cancel') {
        const body = await readBody(req)
        const platformSessionId = String(body.session_id ?? '').trim()
        const runId = String(body.run_id ?? '').trim()
        const entry = platformSessions.get(platformSessionId)
        if (entry !== undefined && (runId === '' || entry.activeRunId === runId)) {
          const agent = ctx.agents.get(entry.harnessSessionId)
          if (typeof agent?.interrupt === 'function') {
            try { await agent.interrupt({ kind: 'user' }) } catch (error) {
              ctx.logger?.debug?.(`superagent: 平台会话中断未生效（由控制面终态兜底）：${String(error?.message ?? error)}`)
            }
          }
          entry.activeRunId = ''
          entry.textParts = []
        }
        sendJson(res, 200, { ok: true })
        return
      }
      sendJson(res, 404, { error: 'not found' })
    } catch (error) {
      ctx.logger?.warn?.(`superagent: 请求处理失败：${String(error?.stack ?? error)}`)
      sendJson(res, 500, { error: String(error?.message ?? error) })
    }
  })

  /**
   * 群回复兜底：根会话每轮结束时若一次都没调用 send_group_message，就把本轮最后一段
   * 助手文本自动发到群里。模型偶尔会忘掉「必须调工具回群」的规则（qwen 系更明显），
   * 没有兜底时结论只会留在 DSH 会话里，群友永远看不到。
   */
  const turnReplies = new Map()
  /**
   * deliverReply 统一回复出口：
   * - 平台沙箱模式（channelPlatformSessions 命中）：只向平台会话事件流上报通用 reply 事件，
   *   不直接调用宿主的 /internal/channel/send，由控制面应用层按绑定渠道（ChannelAdapter.Send）投递；
   * - 本地 local_dsh 模式：直接调本地桥接 /internal/channel/send（m<id>/u<id> 短引用由 Go 解析）。
   */
  async function deliverReply({ text, replyTo, mention }, mapping, signal, label = '回复消息') {
    const cp = channelPlatformSessions.get(mapping.session_id)
    if (cp !== undefined) {
      const sent = await goWrite('/internal/platform/events', {
        method: 'POST',
        body: {
          session_id: cp.platformSessionId,
          run_id: cp.lastRunId,
          type: 'reply',
          text,
          payload: {
            text,
            ...(replyTo ? { reply_to: replyTo } : {}),
            ...(mention ? { mention: mention } : {}),
          },
        },
        signal,
        label: `${label}（reply 事件）`,
      })
      return sent.queued ? 'good-review 项目暂时离线，回复已暂存，恢复连接后由应用层投递' : '回复已提交平台事件流，由应用层投递到群'
    }
    const sent = await goWrite('/internal/channel/send', {
      method: 'POST',
      body: {
        workspace_id: mapping.workspace_id,
        group_id: mapping.group_id,
        text,
        ...(replyTo ? { reply_to: replyTo } : {}),
        ...(mention ? { mention: mention } : {}),
      },
      signal,
      label,
    })
    return sent.queued ? 'good-review 项目暂时离线，消息已暂存，恢复连接后自动发送到群' : '已发送到群'
  }

  function observeTurnEvent(session, event) {
    const sessionId = session?.id
    if (sessionId === undefined || !bySession.has(sessionId)) return
    if (event.type === 'turn/start') {
      turnReplies.set(sessionId, { calledSend: false, text: '' })
      return
    }
    if (event.type === 'tool/call') {
      const state = turnReplies.get(sessionId)
      if (state === undefined) return
      if (event.data?.name === 'send_group_message') state.calledSend = true
      return
    }
    if (event.type === 'assistant/message') {
      const state = turnReplies.get(sessionId)
      if (state === undefined) return
      const texts = (event.data?.message?.content ?? [])
        .filter(part => part?.type === 'text' && typeof part.text === 'string' && part.text.trim() !== '')
        .map(part => part.text.trim())
      if (texts.length > 0) state.text = texts.join('\n\n').trim()
      return
    }
    if (event.type === 'turn/end') {
      const state = turnReplies.get(sessionId)
      turnReplies.delete(sessionId)
      const mapping = bySession.get(sessionId)
      // 同步占用并摘除 channelRun，避免异步投递期间被重复触发
      const channelRun = channelPlatformRuns.get(sessionId)
      if (channelRun !== undefined) channelPlatformRuns.delete(sessionId)
      void (async () => {
        try {
          if (state !== undefined && !state.calledSend && state.text !== '' && mapping !== undefined) {
            ctx.logger?.info?.(`superagent: 根会话 ${sessionId} 本轮没有调用 send_group_message，自动回传回复`)
            await deliverReply({
              text: state.text,
              replyTo: mapping.msg_ref || mapping.source_message_id || '',
              mention: '',
            }, mapping, undefined, '回复兜底').catch(error => {
              ctx.logger?.warn?.(`superagent: 回复兜底失败：${String(error?.message ?? error)}`)
            })
          }
          // 渠道平台模式：根会话首轮 turn 结束把对应平台 Run 置为终态（在回复事件之后写，保证 reply 的 seq 在 run.completed 前）。
          if (channelRun !== undefined) {
            const turnError = event.data?.error ? String(event.data?.error?.message ?? event.data?.error) : ''
            await goWrite('/internal/platform/events', {
              body: turnError !== ''
                ? { session_id: channelRun.platformSessionId, run_id: channelRun.runId, type: 'run.failed', error: turnError, harness_session_id: sessionId }
                : { session_id: channelRun.platformSessionId, run_id: channelRun.runId, type: 'run.completed', text: state?.text ?? '', harness_session_id: sessionId },
              dedupeKey: `channel-platform-end:${channelRun.runId}`,
              label: turnError !== '' ? '渠道平台任务失败事件' : '渠道平台任务完成事件',
            }).catch(error => ctx.logger?.warn?.(`superagent: 渠道平台任务终态回传失败：${String(error?.message ?? error)}`))
          }
        } catch (error) {
          ctx.logger?.warn?.(`superagent: 轮次结束收尾异常：${String(error?.message ?? error)}`)
        }
      })()
    }
  }
  ctx.on?.('session/event', observeTurnEvent, { global: true })
  ctx.on?.('session/event', observePlatformEvent, { global: true })

  /** 平台会话专用 agent 获取/创建：不污染 QQ bySession 映射与群兜底回复逻辑。 */
  async function ensurePlatformAgent(entry) {
    const wanted = String(entry.harnessSessionId ?? '').trim()
    if (wanted !== '') {
      const live = ctx.agents.get(wanted)
      if (live !== undefined && live !== null) {
        ensureSessionPreset(wanted)
        return { agent: live, id: wanted }
      }
      try {
        const resumed = await ctx.agents.resume({ resumeSessionId: wanted })
        const id = resumed.agent?.session?.id ?? resumed.session?.id ?? wanted
        ensureSessionPreset(id)
        return { agent: resumed.agent ?? resumed, id }
      } catch (error) {
        ctx.logger?.warn?.(`superagent: 平台会话 resume 失败，改为新建：${String(error?.message ?? error)}`)
      }
    }
    const sessionId = `platform-${randomUUID()}`
    const cwd = entry.cwd || sessionCwd
    const agentOptions = ctx.get('agentDefaultModel')?.currentSelection?.()
    const preset = await resolveDefaultPreset()
    const handle = await ctx.agents.create({
      sessionId,
      meta: { cwd, ...(preset === undefined ? {} : { agentPreset: preset.id }) },
      ...(agentOptions === undefined ? {} : { agentOptions }),
      ...(preset === undefined ? {} : {
        setup: async (agentCtx) => { await preset.service.mount(agentCtx, preset.id) },
      }),
    })
    ensureSessionPreset(sessionId)
    return { agent: handle.agent ?? handle, id: sessionId }
  }

  /** 平台 Run 事件监听：assistant/message → message.delta，tool/call → tool.called，turn/end → run.completed。 */
  function observePlatformEvent(session, event) {
    const harnessId = session?.id
    if (harnessId === undefined || !platformByHarnessId.has(harnessId)) return
    const platformSessionId = platformByHarnessId.get(harnessId)
    const entry = platformSessions.get(platformSessionId)
    if (entry === undefined || entry.activeRunId === '') return
    const runId = entry.activeRunId

    if (event.type === 'assistant/message') {
      const texts = (event.data?.message?.content ?? [])
        .filter(part => part?.type === 'text' && typeof part.text === 'string' && part.text.trim() !== '')
        .map(part => part.text.trim())
      if (texts.length === 0) return
      const chunk = texts.join('\n\n')
      entry.textParts.push(chunk)
      void goWrite('/internal/platform/events', {
        body: { session_id: platformSessionId, run_id: runId, type: 'message.delta', text: chunk, harness_session_id: harnessId },
        label: '平台消息事件',
      }).catch(error => ctx.logger?.warn?.(`superagent: 平台消息事件回传失败：${String(error?.message ?? error)}`))
      return
    }
    if (event.type === 'tool/call') {
      const toolName = String(event.data?.name ?? '').trim()
      void goWrite('/internal/platform/events', {
        body: { session_id: platformSessionId, run_id: runId, type: 'tool.called', payload: { name: toolName }, harness_session_id: harnessId },
        label: '平台工具事件',
      }).catch(error => ctx.logger?.warn?.(`superagent: 平台工具事件回传失败：${String(error?.message ?? error)}`))
      return
    }
    if (event.type === 'turn/end') {
      entry.activeRunId = ''
      const text = entry.textParts.join('\n\n').trim()
      entry.textParts = []
      const turnError = event.data?.error ? String(event.data?.error?.message ?? event.data?.error) : ''
      void goWrite('/internal/platform/events', {
        ...(turnError !== '' ? {
          body: { session_id: platformSessionId, run_id: runId, type: 'run.failed', error: turnError, harness_session_id: harnessId },
        } : {
          body: { session_id: platformSessionId, run_id: runId, type: 'run.completed', text, harness_session_id: harnessId },
        }),
        dedupeKey: `platform-end:${runId}`,
        label: turnError !== '' ? '平台失败事件' : '平台完成事件',
      }).catch(error => ctx.logger?.warn?.(`superagent: 平台结束事件回传失败：${String(error?.message ?? error)}`))
    }
  }

  ctx.effect(() => {
    server.listen(port, '127.0.0.1', () => {
      ctx.logger?.info?.(`superagent: 插件入口已监听 http://127.0.0.1:${port}（Go=${goBaseUrl()}，outbox=${outboxPath}）`)
    })
    startBackgroundLoop()
    if (envString('HARNESS_HUB_POLL', '') === '1') {
      platformPollTimer = setInterval(() => { void pollOnePlatformRun() }, 1500)
      void pollOnePlatformRun()
    }
    return () => {
      closing = true
      if (loopTimer !== null) {
        clearInterval(loopTimer)
        loopTimer = null
      }
      if (platformPollTimer !== null) {
        clearInterval(platformPollTimer)
        platformPollTimer = null
      }
      server.close()
      for (const record of activations.values()) {
        void record.activation.dispose().catch(() => {})
      }
      activations.clear()
    }
  }, 'superagent.http')

  loadLocalState()
  void restoreMappings()
}
