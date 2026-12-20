import type { FullConfig } from '@playwright/test'

// 工作空间是收到第一条事件才开通的，而整套用例都依赖 /api/debug/* 指向唯一工作空间。
// 这里在 webServer 就绪后推一条 OB12 群消息，把 qq_official_bot_1906xxxx 建出来。
// enableGroupChat 登录管理端并打开 10001 群的普通聊天开关（group_settings.chat_enabled=1）。
async function enableGroupChat(): Promise<void> {
  const loginRes = await fetch('http://localhost:9090/api/login', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ username: 'admin', password: '123456' }),
  })
  const loginBody: any = await loginRes.json()
  const token = loginBody?.data?.token
  if (!token) throw new Error('登录管理端失败，无法开启测试群配置')

  const putRes = await fetch('http://localhost:9090/api/group-settings/qq_official_bot_1906xxxx/10001', {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${token}` },
    body: JSON.stringify({ chat_enabled: true }),
  })
  if (!putRes.ok) throw new Error(`开启测试群 chat_enabled 失败：HTTP ${putRes.status}`)
  const putBody: any = await putRes.json()
  if (putBody?.code !== 200) throw new Error(`开启测试群 chat_enabled 失败：code=${putBody?.code}`)
}

export default async function globalSetup(_config: FullConfig): Promise<void> {
  const body = JSON.stringify({
    id: 'e2e-warmup',
    time: Math.floor(Date.now() / 1000),
    type: 'message',
    detail_type: 'group',
    sub_type: 'normal',
    self: { platform: 'qq', user_id: 'unknown_selfid' },
    account_kind: 'official_bot',
    message_id: 'e2e-warmup',
    message: [{ type: 'text', data: { text: 'e2e warmup' } }],
    alt_message: 'e2e warmup',
    group_id: '10001',
    user_id: '1',
  })

  let lastError: unknown
  for (let attempt = 0; attempt < 50; attempt++) {
    try {
      const res = await fetch('http://127.0.0.1:18091/im/event/1906xxxx', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'X-OneBot-Version': '12' },
        body,
      })
      if (res.status === 204) {
        // 全量接入后新群默认 chat_enabled=0：测试里要在真实 IM 入口跑通聊天/批量回复，
        // 需要显式打开 10001 群的普通聊天开关（与 #启动 / 面板开关同一个字段）。
        await enableGroupChat()
        return
      }
      lastError = new Error(`warmup status ${res.status}`)
    } catch (err) {
      lastError = err
    }
    await new Promise((resolve) => setTimeout(resolve, 200))
  }
  throw new Error(`无法开通测试工作空间：${lastError}`)
}
