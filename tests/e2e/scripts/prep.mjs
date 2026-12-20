// 在 playwright test 之前同步准备测试环境（由 pnpm test 脚本调用）。
//
// 为什么必须放在这里而不是 Playwright 的 globalSetup：
//   Playwright 的 webServer 先于 globalSetup 启动。若在 globalSetup 里才构建二进制、
//   写 config.yaml，webServer 启动二进制时可能读到上一轮残留的旧二进制/旧配置
//   （本用例就踩过：残留 config 的 llm_send_count=200 被当作最新配置加载）。
//   把准备挪到 npm 脚本里，保证 playwright 启动前 .workdir 已是干净、确定的状态。
import { execSync, execFileSync } from 'node:child_process'
import { existsSync, mkdirSync, copyFileSync, readFileSync, writeFileSync, rmSync } from 'node:fs'
import path from 'node:path'

const e2eDir = path.resolve(import.meta.dirname, '..')
const repoRoot = path.resolve(e2eDir, '../..')
const frontendDir = path.join(repoRoot, 'web/frontend')
const embedDir = path.join(repoRoot, 'web/server/static/frontend')
const workdir = path.join(e2eDir, '.workdir')
const exeName = process.platform === 'win32' ? 'good-review-test.exe' : 'good-review-test'
const exePath = path.join(workdir, exeName)

function copyDir(src, dest) {
  rmSync(dest, { recursive: true, force: true })
  mkdirSync(dest, { recursive: true })
  if (process.platform === 'win32') {
    execSync(`xcopy /e /i /y "${src}" "${dest}"`, { stdio: 'inherit' })
  } else {
    execSync(`cp -r "${src}/." "${dest}/"`, { stdio: 'inherit' })
  }
}

mkdirSync(workdir, { recursive: true })

// 1. 确保内嵌前端存在（缺失或 FORCE_FRONTEND_BUILD=1 时重建）——必须在 go build 之前
if (process.env.FORCE_FRONTEND_BUILD === '1' || !existsSync(path.join(embedDir, 'index.html'))) {
  execSync('pnpm run build:h5', { cwd: frontendDir, stdio: 'inherit' })
  copyDir(path.join(frontendDir, 'dist/build/h5'), embedDir)
}

// 2. 写入测试 config.yaml / secret.yaml / prompt_system.yaml，覆盖任何残留旧配置。
// fixtures/secret.yaml 里的 database_password 只是占位值（真实密码不进版本库）：
// 从 GOOD_REVIEW_DATABASE_PASSWORD 或仓库根 secret.yaml 读取真实密码后回填到 .workdir。
function resolveDatabasePassword(fixtureSecretText) {
  const fromEnv = String(process.env.GOOD_REVIEW_DATABASE_PASSWORD ?? '').trim()
  if (fromEnv !== '') return fromEnv
  const rootSecret = path.join(repoRoot, 'secret.yaml')
  if (existsSync(rootSecret)) {
    const m = readFileSync(rootSecret, 'utf8').match(/^\s*database_password\s*:\s*"([^"\r\n#]*)"/m)
    if (m && m[1].trim() !== '') return m[1].trim()
  }
  const m = fixtureSecretText.match(/^\s*database_password\s*:\s*"([^"\r\n#]*)"/m)
  return m ? m[1].trim() : ''
}

copyFileSync(path.join(e2eDir, 'fixtures/config.yaml'), path.join(workdir, 'config.yaml'))
const fixtureSecretText = readFileSync(path.join(e2eDir, 'fixtures/secret.yaml'), 'utf8')
const databasePassword = resolveDatabasePassword(fixtureSecretText)
const workSecretText = databasePassword === ''
  ? fixtureSecretText
  : fixtureSecretText.replace(/^(\s*database_password\s*:\s*).*$/m, `$1"${databasePassword}"`)
writeFileSync(path.join(workdir, 'secret.yaml'), workSecretText)
copyFileSync(path.join(e2eDir, 'fixtures/prompt_system.yaml'), path.join(workdir, 'prompt_system.yaml'))

// 3. 清理上次运行残留的提示词与本地档案
//    （避免脏关键字与旧消息污染新一轮断言；workspaces 目录是旧版本遗留，顺手清掉）
rmSync(path.join(workdir, 'prompt_custom.yaml'), { force: true })
rmSync(path.join(workdir, 'workspaces'), { recursive: true, force: true })
// 数据库改用 PostgreSQL（good_review_test 库的 e2e schema）：每轮重建干净 schema。
// 旧 SQLite 文件已不再使用，顺手清掉遗留文件。
for (const suffix of ['', '-wal', '-shm']) {
  rmSync(path.join(workdir, `state.db${suffix}`), { force: true })
}
resetE2ESchema()

// resetE2ESchema 重建 e2e 用的 PostgreSQL schema（fixtures/config.yaml 的 database 段）。
function resetE2ESchema() {
  const configText = readFileSync(path.join(e2eDir, 'fixtures/config.yaml'), 'utf8')
  const secretText = readFileSync(path.join(e2eDir, 'fixtures/secret.yaml'), 'utf8')
  const field = (text, key, fallback) => {
    const m = text.match(new RegExp(`^\\s*${key}\\s*:\\s*"?([^"\\r\\n#]+)"?`, 'm'))
    return m ? m[1].trim() : fallback
  }
  const db = {
    host: field(configText, 'host', '127.0.0.1'),
    port: field(configText, 'port', '5432'),
    dbname: field(configText, 'dbname', 'good_review_test'),
    user: field(configText, 'user', 'good_review'),
    schema: field(configText, 'schema', 'e2e'),
  }
  const password = resolveDatabasePassword(secretText)
  const candidates = [
    process.env.PSQL_BIN,
    'psql',
    'C:/Program Files/PostgreSQL/18/bin/psql.exe',
    'C:/Program Files/PostgreSQL/17/bin/psql.exe',
    'C:/Program Files/PostgreSQL/16/bin/psql.exe',
  ].filter(Boolean)
  const psql = candidates.find((bin) => {
    if (bin.includes('/') || bin.includes('\\')) return existsSync(bin)
    try {
      execFileSync(bin, ['--version'], { stdio: 'ignore' })
      return true
    } catch {
      return false
    }
  })
  if (!psql) {
    throw new Error('找不到 psql：请把 PostgreSQL 的 bin 目录加入 PATH，或设置 PSQL_BIN 环境变量')
  }
  const sql = `DROP SCHEMA IF EXISTS ${db.schema} CASCADE; CREATE SCHEMA ${db.schema};`
  execFileSync(
    psql,
    ['-w', '-v', 'ON_ERROR_STOP=1', '-h', db.host, '-p', db.port, '-U', db.user, '-d', db.dbname, '-c', sql],
    { stdio: 'inherit', env: { ...process.env, PGPASSWORD: password } },
  )
  console.log(`[prep] PostgreSQL schema ${db.dbname}.${db.schema} 已重建`)
}

// 4. 构建测试二进制（内嵌当前前端）
execSync(`go build -o "${exePath}" ./cmd/good-review`, { cwd: repoRoot, stdio: 'inherit' })

console.log(`[prep] binary ready at ${exePath}`)
