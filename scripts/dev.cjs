// npm run dev: the Go server (the API and the logins, 127.0.0.1:8081) and `next dev` (the screens, 127.0.0.1:3000),
// which passes /api to the Go server (next.config.mjs). When one stops, the other is stopped too. Both read the
// environment of .env.local, loaded here (the Go server does not read .env files itself).
const { spawn } = require('node:child_process')
const fs = require('node:fs')
const path = require('node:path')

const root = path.join(__dirname, '..')
const env = { ...process.env }
const file = path.join(root, '.env.local')
if (fs.existsSync(file)) {
  for (const line of fs.readFileSync(file, 'utf8').split(/\r?\n/)) {
    const match = line.match(/^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)\s*$/)
    if (!match || line.trimStart().startsWith('#')) continue
    let value = match[2]
    if (/^(['"]).*\1$/.test(value)) value = value.slice(1, -1)
    if (env[match[1]] === undefined) env[match[1]] = value
  }
}

// PORT is Next.js's port here: the Go server keeps its own (127.0.0.1:8081), or it would take Next.js's.
const { PORT: _nextPort, ...goEnv } = env

const children = [
  spawn('go', ['run', './server/cmd/typle-web'], { cwd: root, env: goEnv, stdio: 'inherit' }),
  spawn(process.execPath, [require.resolve('next/dist/bin/next'), 'dev', '--hostname', '127.0.0.1'], { cwd: root, env, stdio: 'inherit' }),
]
let stopping = false
const stop = code => {
  if (stopping) return
  stopping = true
  for (const child of children) if (child.exitCode === null) child.kill('SIGTERM')
  process.exitCode = code ?? 0
}
for (const child of children) {
  child.on('exit', code => stop(code))
  child.on('error', error => { console.error(error.message); stop(1) })
}
process.on('SIGINT', () => stop(0))
process.on('SIGTERM', () => stop(0))
