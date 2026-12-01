import { test, expect } from '@playwright/test'
import { debugReset, debugState } from './helpers'

// 批量回复冒烟：从真实 IM 入口投递三条 @ 消息，走完 sync → assets → agent，
// 验证它们进同一轮裁判与生成（而不是每条各调一次模型）。
//
// 出站地址在测试配置里是死地址，发不出去；这里只断言模型侧与缓存侧的证据。
// 每条回复引用自己的触发消息由 speech/bot 包的集成测试覆盖。

const IM_URL = 'http://127.0.0.1:18090/im/event/1906xxxx'
const SELF_ID = 'e2e-bot'

function eventBody(index: number) {
  const messageId = `e2e-batch-${Date.now()}-${index}`
  return {
    id: messageId,
    time: Math.floor(Date.now() / 1000),
    type: 'message',
    detail_type: 'group',
    sub_type: 'normal',
    self: { platform: 'qq', user_id: SELF_ID },
    account_kind: 'official_bot',
    message_id: messageId,
    message: [
      { type: 'text', data: { text: `批量问题${index}` } },
      { type: 'mention', data: { user_id: SELF_ID } },
    ],
    alt_message: `@测试 批量问题${index}`,
    group_id: '10001',
    user_id: `batch-user-${index}`,
  }
}

test('batch-reply：三条 @ 消息进同一轮裁判与生成', async ({ request }) => {
  await debugReset(request)

  const bodies = [1, 2, 3].map((i) => eventBody(i))
  for (const body of bodies) {
    const res = await request.post(IM_URL, {
      headers: { 'X-OneBot-Version': '12' },
      data: body,
    })
    expect(res.status(), 'IM 入口应接收事件').toBe(204)
  }

  // 等第一轮生成落地（FakeLLM 的 ChatStructured 被调用）。
  const deadline = Date.now() + 15_000
  let judges: any[] = []
  let gens: any[] = []
  while (Date.now() < deadline) {
    const state = await debugState(request)
    judges = state.json_calls || []
    gens = state.structured_calls || []
    if (gens.length > 0) break
    await new Promise((r) => setTimeout(r, 100))
  }

  expect(judges.length, '三条消息应只触发一次裁判').toBe(1)
  const judgeUser = judges[0].Messages.at(-1).Content as string
  expect((judgeUser.match(/message_id=/g) || []).length, '裁判候选应为三条').toBe(3)

  expect(gens.length, '应发生一次批量生成').toBeGreaterThanOrEqual(1)
  const genUser = gens[0].Messages.at(-1).Content as string
  expect(genUser).toContain('【需要回复的消息】')
  expect((genUser.match(/\nid=/g) || []).length, '生成候选应为三条').toBe(3)

  // 三条入站消息都写进了群聊缓存，说明 agent 确实处理过它们。
  const state = await debugState(request)
  const group = (state.groups || []).find((g: any) => g.group_id === '10001')
  expect(group, '群 10001 应出现在缓存里').toBeTruthy()
  const cachedIDs = new Set((group.messages || []).map((m: any) => String(m.msg_id)))
  const missing = bodies.map((b) => b.message_id).filter((id) => !cachedIDs.has(id))
  expect(missing, `缓存里缺少消息；实际有：${JSON.stringify([...cachedIDs])}`).toEqual([])

  // 攒批窗口过后确认没有第二轮裁判：三条消息只烧了一次裁判。
  await new Promise((r) => setTimeout(r, 800))
  const after = await debugState(request)
  expect((after.json_calls || []).length, '不应出现第二轮裁判').toBe(1)
})
