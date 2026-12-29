import { test, expect } from '@playwright/test'
import { authHeaders, loginToken } from './helpers'

// 真实编译二进制 + 真实 PostgreSQL 冒烟：验证应用作用域票据 -> scoped Cookie 主链路与管理接口隔离。
test('平台管理台应用作用域入口冒烟', async ({ request }) => {
  const adminToken = await loginToken(request)

  // 1) 管理员换取入口票据：即使显式传租户/App，服务端仍只签发 default / good-review。
  const ticketResp = await request.post('/api/platform/console-ticket?tenant_id=team-x&app_id=other-app', {
    headers: authHeaders(adminToken),
    data: { tenant_id: 'team-x', app_id: 'other-app' },
  })
  expect(ticketResp.status()).toBe(200)
  const tk = await ticketResp.json()
  expect(tk.tenant_id).toBe('default')
  expect(tk.app_id).toBe('good-review')
  expect(tk.url).toContain('/platform-console/?ticket=')
  const jumpUrl = new URL(tk.url, 'http://localhost:9090')
  expect(jumpUrl.searchParams.get('ticket')).toBe(tk.ticket)
  expect(jumpUrl.searchParams.has('tenant_id')).toBe(false)
  expect(jumpUrl.searchParams.has('app_id')).toBe(false)

  // 2) 公开兑换接口下发 HttpOnly / SameSite=Lax scoped Cookie，票据一次性。
  const exResp = await request.post('/api/platform/console-exchange', { data: { ticket: tk.ticket } })
  expect(exResp.status()).toBe(200)
  const setCookie = exResp.headers()['set-cookie'] || ''
  expect(setCookie).toContain('platform_console_session=')
  expect(setCookie).toContain('HttpOnly')
  expect(setCookie).toContain('SameSite=Lax')
  expect(setCookie).toContain('Path=/api/platform')
  const exBody = await exResp.json()
  expect(exBody).toMatchObject({ mode: 'scoped', tenant_id: 'default', app_id: 'good-review' })

  const replay = await request.post('/api/platform/console-exchange', { data: { ticket: tk.ticket } })
  expect(replay.status()).toBe(401)

  const cookie = setCookie.split(';')[0]
  const scopedCookieHeaders = { Cookie: cookie }

  // 3) scoped 身份探测与列表查询：query 中指定跨 scope 过滤也不会越权。
  const sessionResp = await request.get('/api/platform/console-session', { headers: scopedCookieHeaders })
  expect(sessionResp.status()).toBe(200)
  expect(await sessionResp.json()).toMatchObject({ mode: 'scoped', tenant_id: 'default', app_id: 'good-review' })

  const listResp = await request.get('/api/platform/sessions?tenant_id=team-x&app_id=other-app', {
    headers: scopedCookieHeaders,
  })
  expect(listResp.status()).toBe(200)
  const list = await listResp.json()
  for (const item of list.items || []) {
    expect(item.tenant_id).toBe('default')
    expect(item.app_id).toBe('good-review')
  }

  // 4) scoped 身份不能访问平台管理接口。
  for (const path of [
    '/api/platform/overview',
    '/api/platform/tenants',
    '/api/platform/apps',
    '/api/platform/api-keys',
    '/api/platform/templates',
    '/api/platform/quotas',
    '/api/platform/webhooks',
    '/api/platform/audit',
    '/api/platform/usage',
    '/api/platform/secrets/status',
  ]) {
    const resp = await request.get(path, { headers: scopedCookieHeaders })
    expect(resp.status(), path).toBe(403)
    expect((await resp.json()).code).toBe('SCOPE_FORBIDDEN')
  }

  // 5) scoped token 不能当作管理员 JWT 复用；管理员 JWT 仍可访问全局管理接口。
  const scopedToken = cookie.slice(cookie.indexOf('=') + 1)
  const v1 = await request.get('/v1/info', { headers: authHeaders(scopedToken) })
  expect(v1.status()).not.toBe(200)
  const mainApi = await request.get('/api/status', { headers: authHeaders(scopedToken) })
  expect(mainApi.status()).toBe(401)

  const adminTenants = await request.get('/api/platform/tenants', { headers: authHeaders(adminToken) })
  expect(adminTenants.status()).toBe(200)

  // 6) 平台管理台静态页已切换为票据兑换 + Cookie 模式。
  const pageResp = await request.get('/platform-console/')
  expect(pageResp.status()).toBe(200)
  const html = await pageResp.text()
  expect(html).toContain('/api/platform/console-exchange')
  expect(html).toContain('platform_console_scoped_mode')
  expect(html).not.toContain("urlParams.get('tenant_id')")
})
