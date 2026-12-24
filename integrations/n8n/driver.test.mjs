// Runs the driver as the bridge does, against a server that answers as n8n 3.7.5 and 2.50.19 do: node --test 'integrations/**/*.test.mjs'
// The recipe (docs/recipes/n8n.md) runs it with a real n8n.
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { chmod, mkdtemp, readdir, rm, writeFile } from 'node:fs/promises'
import { createServer } from 'node:http'
import { tmpdir } from 'node:os'
import { delimiter, join } from 'node:path'
import { afterEach, beforeEach, test } from 'node:test'
import { isDeepStrictEqual } from 'node:util'

const driver = join(import.meta.dirname, 'driver.mjs')
const copy = structuredClone

const node = (value) => [{ id: 'a1', name: 'Set', type: 'n8n-nodes-base.set', typeVersion: 3.4, position: [0, 0], parameters: { value } }]
const body = (id, value, more) => ({
  id, name: `Workflow ${id}`, nodes: node(value), connections: { Set: { main: [[]] } }, nodeGroups: [], settings: { executionOrder: 'v1' }, tags: [], published: true, ...more,
})

// N8n is what the driver needs of an n8n, with the rules that were seen on the real one.
class N8n {
  workflows = new Map()
  tags = [{ id: 't1', name: 'team' }]
  credentials = [{ id: 'c1', name: 'Known' }]
  requests = []
  clock = Date.parse('2026-12-24T00:00:00Z')
  // broken is a fault of this server itself, and none of the driver.
  broken
  // down is a service that the triggers of the workflows cannot reach. This n8n starts them within the call, as one does that runs with
  // N8N_USE_WORKFLOW_PUBLICATION_SERVICE=false. The others do it afterwards, and a call does not fail for it.
  down = false
  // before is called with each request, and can answer it, or do something at that moment.
  before = () => {}

  now() {
    this.clock += 7
    return new Date(this.clock).toISOString()
  }

  // make puts a workflow there, as a person would.
  make(b) {
    const w = {
      id: b.id, name: b.name, nodes: this.resolved(b.nodes), connections: b.connections, nodeGroups: b.nodeGroups ?? [], settings: b.settings ?? {}, isArchived: false,
      tags: (b.tags ?? []).map((name) => this.tags.find((tag) => tag.name === name)), versionId: randomUUID(), versionCounter: 1, updatedAt: this.now(),
      activeVersionId: null, activeVersion: null, active: false, pinData: { Set: [{ json: { of: 'a person' } }] }, staticData: { last: 1 },
      shared: [{ project: { name: 'Owner <owner@example.org>' } }],
    }
    this.workflows.set(w.id, w)
    if (b.published) this.publish(w)
    return w
  }

  // resolved are nodes as n8n keeps them: it takes the one credential of that name when it has none with that ID.
  resolved(nodes) {
    return copy(nodes).map((n) => {
      for (const [type, c] of Object.entries(n.credentials ?? {})) {
        n.credentials[type] = this.credentials.find(({ id }) => id === c.id) ?? this.credentials.find(({ name }) => name === c.name) ?? c
      }
      return n
    })
  }

  // seconds is the time that a write gets which is no save: a whole second.
  seconds() {
    return new Date(Math.floor(this.clock / 1000) * 1000).toISOString()
  }

  // starts has the triggers of the published version start. When they cannot, n8n switches the workflow off, and says no to a call that it carried out.
  starts(w) {
    if (!this.down) return [200, copy(w)]
    this.unpublish(w)
    w.updatedAt = this.seconds()
    return [400, { message: 'Authorization failed - please check your credentials' }]
  }

  publish(w) {
    Object.assign(w, {
      active: true, activeVersionId: w.versionId,
      activeVersion: copy({ versionId: w.versionId, nodes: w.nodes, connections: w.connections, nodeGroups: w.nodeGroups, name: null, authors: 'Owner' }),
    })
  }

  unpublish(w) {
    Object.assign(w, { active: false, activeVersionId: null, activeVersion: null })
  }

  // save is an edit: a name alone makes no version, the settings alone count and make none, and another content makes one. Settings that are not named
  // stay, and two of them have a value that takes them away.
  save(w, b) {
    const settings = { ...w.settings, ...b.settings }
    for (const name of ['timezone', 'errorWorkflow']) if (settings[name] === 'DEFAULT') delete settings[name]
    // It takes this one, and does nothing with it.
    if (b.settings?.binaryMode) settings.binaryMode = w.settings.binaryMode
    const next = { nodes: b.nodes ? this.resolved(b.nodes) : w.nodes, connections: b.connections ?? w.connections, nodeGroups: b.nodeGroups ?? w.nodeGroups }
    const edited = !isDeepStrictEqual(next, { nodes: w.nodes, connections: w.connections, nodeGroups: w.nodeGroups })
    if (edited) w.versionId = randomUUID()
    if (edited || !isDeepStrictEqual(settings, w.settings)) w.versionCounter++
    Object.assign(w, copy(next), { name: b.name ?? w.name, settings: copy(settings), updatedAt: this.now() })
  }

  // refuse is why n8n does not publish the version that the workflow has.
  refuse(w) {
    const missing = w.nodes.flatMap((n) => Object.values(n.credentials ?? {})).find((c) => !this.credentials.some(({ id }) => id === c.id))
    return missing && [400, `Cannot publish workflow: Credential "${missing.name}" no longer exists.`]
  }

  answer(method, path, query, b) {
    const page = (all) => {
      const from = Number(query.get('cursor') ?? 0), to = from + Number(query.get('limit'))
      return [200, { data: copy(all.slice(from, to)), nextCursor: to < all.length ? String(to) : null }]
    }
    if (path === '/tags') {
      if (method === 'GET') return page(this.tags)
      const name = b.name.trim()
      if (this.tags.some((tag) => tag.name === name)) return [409, { message: 'Tag already exists' }]
      this.tags.push({ id: `t${this.tags.length + 1}`, name })
      return [201, this.tags.at(-1)]
    }
    const [, , id, act] = path.split('/')
    if (id === undefined) return page([...this.workflows.values()].map(({ versionCounter, pinData, ...w }) => w))
    const w = this.workflows.get(decodeURIComponent(id))
    if (!w) return [404, { message: 'Not Found' }]
    const done = () => [200, copy(w)]
    switch (`${method} ${act ?? ''}`) {
      case 'GET ':
        return done()
      case 'PUT ': {
        const strange = Object.keys(b).find((name) => !['name', 'nodes', 'connections', 'settings', 'nodeGroups'].includes(name))
        if (strange) return [400, { message: `request/body Unrecognized key: "${strange}"` }]
        if (!b.settings) return [400, { message: "request/body must have required property 'settings'" }]
        if (w.isArchived) return [400, { message: 'Cannot update an archived workflow.' }]
        const settings = copy(w.settings)
        this.save(w, b)
        // Another setting is live at once, so the published version starts anew, whatever the call says of publishing.
        if (w.activeVersionId && !isDeepStrictEqual(settings, w.settings)) {
          const [code, value] = this.starts(w)
          if (code !== 200) return [code, value]
        }
        const no = w.activeVersionId && query.get('publishIfActive') !== 'false' && this.refuse(w)
        if (no) return [no[0], { message: no[1] }]
        if (w.activeVersionId && query.get('publishIfActive') !== 'false') this.publish(w)
        return done()
      }
      case 'POST publish': {
        const no = this.refuse(w)
        if (no) return [no[0], { message: no[1] }]
        if (b.versionId !== w.versionId) return [400, { message: 'Version not found' }]
        this.publish(w)
        return this.starts(w)
      }
      case 'POST unpublish':
        this.unpublish(w)
        return done()
      case 'POST archive':
      case 'POST unarchive':
        this.unpublish(w)
        w.versionId = randomUUID()
        w.updatedAt = this.seconds()
        w.isArchived = act === 'archive'
        return done()
      case 'PUT tags':
        if (b.some((tag) => tag.id === undefined)) return [400, { message: "request/body/0 must have required property 'id'" }]
        if (new Set(b.map(({ id }) => id)).size < b.length) return [404, { message: 'Some tags not found' }]
        w.tags = b.map(({ id }) => this.tags.find((tag) => tag.id === id))
        return [200, w.tags]
    }
    return [405, { message: 'Method not allowed' }]
  }

  // importing is the command `n8n import:workflow --separate`. It writes over a workflow that is there, skips a file without nodes, and imports none
  // when there is something wrong with one.
  importing(all) {
    const whole = all.filter((b) => b.nodes && b.connections)
    if (whole.some((b) => !Array.isArray(b.nodes))) return 'workflow.nodes.forEach is not a function'
    const id = whole.map((b) => b.id).find((id) => !/^[\w-]{1,36}$/.test(id))
    if (id) return `Invalid workflow ids: ${id}`
    for (const { nodes } of whole) {
      const twice = nodes.find((n, i) => nodes.findIndex(({ name }) => name === n.name) < i)
      if (twice) return `Workflow structure is invalid. (duplicate_node_name): Duplicate node name "${twice.name}"`
    }
    for (const b of whole) this.make({ ...b, published: false })
  }

  async start() {
    const answer = async (request, response) => {
      let text = ''
      for await (const piece of request) text += piece
      const { pathname, searchParams } = new URL(request.url, 'http://n8n')
      const b = text === '' ? undefined : JSON.parse(text)
      const reply = (code, value, headers) => {
        response.writeHead(code, { 'Content-Type': 'application/json', ...headers })
        response.end(JSON.stringify(value))
      }
      if (pathname === '/command') {
        this.requests.push('import:workflow')
        const fault = (await this.fault) ?? this.importing(b)
        return reply(fault ? 500 : 200, { fault })
      }
      const path = pathname.replace('/api/v1', '')
      this.requests.push(`${request.method} ${path}`)
      if (request.headers['x-n8n-api-key'] !== 'the key') return reply(401, { message: 'unauthorized' })
      const said = await this.before(request.method, path, searchParams)
      if (said === 'hang up') return request.socket.destroy()
      reply(...(said ?? this.answer(request.method, path, searchParams, b)))
    }
    this.server = createServer((request, response) => {
      answer(request, response).catch((error) => {
        this.broken = error
        request.socket.destroy()
      })
    })
    await new Promise((resolve) => this.server.listen(0, '127.0.0.1', resolve))
    return `http://127.0.0.1:${this.server.address().port}`
  }
}

let n8n, dir, env

beforeEach(async () => {
  n8n = new N8n()
  dir = await mkdtemp(join(tmpdir(), 'driver-test-'))
  const url = await n8n.start()
  await writeFile(join(dir, 'key'), 'the key\n')
  // The command of n8n: it reads the file that it is given, and has the server above do the rest.
  await writeFile(join(dir, 'n8n'), `#!${process.execPath}
const { readdirSync, readFileSync } = require('node:fs')
const [, , verb, separate, input] = process.argv
if (verb !== 'import:workflow' || separate !== '--separate' || !input.startsWith('--input=')) { console.error('what is ' + verb); process.exit(2) }
const from = input.slice(8)
const all = readdirSync(from).filter((name) => name.endsWith('.json')).map((name) => JSON.parse(readFileSync(from + '/' + name)))
console.log('Importing')
fetch('${url}/command', { method: 'POST', body: JSON.stringify(all) }).then((answer) => answer.json()).then(({ fault }) => {
  if (fault) { console.error('An error occurred while importing workflows.\\n' + fault); process.exit(1) }
})
`)
  await chmod(join(dir, 'n8n'), 0o755)
  await writeFile(join(dir, 'empty'), '\n')
  env = { ...process.env, PATH: dir + delimiter + process.env.PATH, N8N_URL: url, N8N_API_KEY_FILE: join(dir, 'key'), TMPDIR: dir }
})

afterEach(async () => {
  n8n.server.closeAllConnections()
  n8n.server.close()
  const left = (await readdir(dir)).filter((name) => name.startsWith('treebind-'))
  await rm(dir, { recursive: true, force: true })
  assert.equal(n8n.broken, undefined)
  assert.deepEqual(left, [], 'the driver leaves a file behind')
})

// run calls the driver, and gives what it wrote.
async function run(verb, objects) {
  const child = spawn(process.execPath, [driver, verb], { env })
  child.stdin.on('error', () => {})
  child.stdin.end(objects === undefined ? '' : JSON.stringify({ objects }))
  let out = '', log = ''
  child.stdout.on('data', (data) => { out += data })
  child.stderr.on('data', (data) => { log += data })
  const code = await new Promise((resolve) => child.on('close', resolve))
  return { code, log, out: code === 0 ? JSON.parse(out) : out }
}

async function listed(id) {
  const { code, out, log } = await run('list')
  assert.equal(code, 0, log)
  return id === undefined ? out.objects : out.objects.find((o) => o.id === id)
}

// put gives the one result of the one object.
async function put(id, revision, b) {
  const { code, out, log } = await run('put', [{ id, revision, body: b }])
  assert.equal(code, 0, log)
  assert.ok(out.results.length <= 1)
  return { ...out.results[0], log }
}

test('the list has what a person made, and nothing else', async () => {
  n8n.make(body('a', 1, { tags: ['team'] }))
  n8n.make(body('b', 1, { published: false }))
  Object.assign(n8n.workflows.get('b'), { tags: undefined, nodeGroups: undefined })
  n8n.make(body('c', 1)).isArchived = true
  const objects = await listed()
  assert.deepEqual(objects.map((o) => o.body), [body('a', 1, { tags: ['team'] }), body('b', 1, { published: false })])
  assert.deepEqual(objects.map((o) => [o.id, o.edited]), [['a', false], ['b', false]])
  assert.ok(!JSON.stringify(objects).includes('wner'), 'the name of the owner is in the list')
  assert.deepEqual(n8n.requests, ['GET /workflows'], 'a list of one page is read once')
})

test('of a published workflow the list has the published version, and says that there is an edit', async () => {
  const w = n8n.make(body('a', 1))
  const before = await listed('a')
  n8n.save(w, { nodes: node(2) })
  const edited = await listed('a')
  assert.deepEqual(edited.body, body('a', 1))
  assert.equal(edited.edited, true)
  assert.notEqual(edited.revision, before.revision)
  // A version with the same content is no edit.
  n8n.save(w, { nodes: node(1) })
  assert.equal((await listed('a')).edited, false)
})

test('every write gives another revision', async () => {
  const w = n8n.make(body('a', 1))
  const seen = new Set([(await listed('a')).revision])
  const writes = {
    'an edit': () => n8n.save(w, { nodes: node(2) }),
    'an edit that brings it back': () => n8n.save(w, { nodes: node(1) }),
    'a publish': () => n8n.publish(w),
    'an unpublish': () => n8n.unpublish(w),
    'a name': () => n8n.save(w, { name: 'Another' }),
    'a setting': () => n8n.save(w, { settings: { timezone: 'UTC' } }),
    'a tag': () => { w.tags = [n8n.tags[0]] },
    'a save of the same': () => n8n.save(w, {}),
  }
  for (const [what, write] of Object.entries(writes)) {
    write()
    const { revision } = await listed('a')
    assert.ok(!seen.has(revision), `${what} gives a revision that was there before`)
    seen.add(revision)
  }
  assert.equal((await listed('a')).revision, (await listed('a')).revision)
})

test('a list of many pages is whole, also when a workflow is deleted between two of them', async () => {
  for (let i = 0; i < 600; i++) n8n.make(body(`w${i}`, i))
  let pages = 0
  n8n.before = (method, path, query) => {
    if (query.get('cursor') && ++pages === 1) n8n.workflows.delete('w0')
  }
  const ids = (await listed()).map((o) => o.id).sort()
  assert.deepEqual(ids, [...n8n.workflows.keys()].sort())
})

test('a list is whole when one workflow is deleted and one is made while it is read', async () => {
  for (let i = 0; i < 300; i++) n8n.make(body(`w${i}`, i))
  // The second time that it is read, the first page loses one, the second page begins one too late, and the new one makes up for it in the number.
  let seconds = 0
  n8n.before = (method, path, query) => {
    if (!query.get('cursor') || ++seconds !== 2) return
    n8n.workflows.delete('w0')
    n8n.make(body('new', 1))
  }
  assert.deepEqual((await listed()).map((o) => o.id).sort(), [...n8n.workflows.keys()].sort())
})

test('a list that never comes to rest is an error', async () => {
  for (let i = 0; i < 300; i++) n8n.make(body(`w${i}`, i))
  let next = 0
  n8n.before = (method, path, query) => {
    if (query.get('cursor')) n8n.workflows.delete(`w${next++}`)
  }
  const { code, log } = await run('list')
  assert.equal(code, 1)
  assert.match(log, /has no end/)
})

for (const [what, [before, want]] of Object.entries({
  'n8n is starting': [() => [503, { message: 'n8n is starting up. Please wait' }], /^n8n says 503\n$/],
  'the connection breaks': [() => 'hang up', /^n8n does not answer: \w+\n$/],
  'the key is not one of n8n': [() => [401, { message: 'unauthorized' }], /^n8n says 401: unauthorized\n$/],
  'another program answers': [() => [404, 'nothing'], /^n8n says 404: no reason\n$/],
  'the second page fails': [(m, p, query) => (query.get('cursor') ? [500, {}] : [200, { data: [], nextCursor: '1' }]), /^n8n says 500\n$/],
  'the published version is not there': [() => { n8n.workflows.get('a').activeVersion = null }, /does not give the published version of a\n$/],
})) {
  test(`the list is an error when ${what}`, async () => {
    n8n.make(body('a', 1))
    n8n.before = before
    const { code, out, log } = await run('list')
    assert.deepEqual([code, out], [1, ''])
    assert.match(log, want)
  })
}

test('the list is an error when there is no key yet', async () => {
  for (const name of ['none', 'empty']) {
    env.N8N_API_KEY_FILE = join(dir, name)
    const { code, log } = await run('list')
    assert.equal(code, 1)
    assert.equal(log, `there is no API key of n8n in ${join(dir, name)}\n`)
  }
})

test('a new workflow is made with its ID, its tags and its state', async () => {
  const objects = [
    { id: 'a', revision: '', body: body('a', 1, { tags: ['new', 'other', 'team'] }) },
    { id: 'b', revision: '', body: body('b', 2, { published: false }) },
  ]
  const { code, out, log } = await run('put', objects)
  assert.equal(code, 0, log)
  assert.deepEqual(out.results.map((r) => [r.id, r.error, r.now.body]), objects.map((o) => [o.id, undefined, o.body]))
  assert.deepEqual((await listed()).map(({ id, ...now }) => now), out.results.map((r) => { const { id, ...now } = r.now; return now }))
  assert.deepEqual(n8n.tags.map((tag) => tag.name), ['team', 'new', 'other'])
  assert.equal(n8n.requests.filter((r) => r === 'import:workflow').length, 1, 'the command takes seconds, and is run once for all')
})

test('a file that is no workflow is refused, and does not hold up the others', async () => {
  const files = {
    name: body('a', 1, { name: '' }), 'a long name': body('b', 1, { name: 'x'.repeat(129) }), 'no name': body('c', 1, { name: undefined }),
    nodes: body('d', 1, { nodes: 'x' }), 'a node': body('e', 1, { nodes: [null] }), 'no nodes': body('f', 1, { nodes: undefined }),
    connections: body('g', 1, { connections: [] }), 'no connections': body('h', 1, { connections: undefined }),
    nodeGroups: body('i', 1, { nodeGroups: {} }), settings: body('j', 1, { settings: null }), tags: body('k', 1, { tags: 'team' }), 'a tag': body('l', 1, { tags: [1] }),
    'an empty tag': body('n', 1, { tags: [''] }),
    published: body('m', 1, { published: 'yes' }),
  }
  const good = body('z', 1, { name: 'x'.repeat(128) })
  const { out } = await run('put', [...Object.values(files), good].map((b) => ({ id: b.id, revision: '', body: b })))
  for (const [i, what] of Object.keys(files).entries()) {
    assert.match(out.results[i].error, new RegExp(`^${what.split(' ').at(-1).replace(/^(node|tag)$/, '$1s')} in its file has to be `), what)
  }
  assert.deepEqual([out.results.at(-1).id, out.results.at(-1).error], ['z', undefined])
  assert.deepEqual([...n8n.workflows.keys()], ['z'])
  assert.equal((await put('z', out.results.at(-1).now.revision, body('z', 1, { nodes: 'x' }))).error, 'nodes in its file has to be a list of objects')
})

test('the reason is the last line of the command when n8n cannot import', async () => {
  n8n.fault = 'the database is locked'
  const { error, now, log } = await put('a', '', body('a', 1))
  assert.deepEqual([error, now], ['n8n did not import it: the database is locked', undefined])
  assert.match(log, /An error occurred while importing workflows/)
  env.PATH = join(dir, 'nothing')
  assert.match((await put('a', '', body('a', 1))).error, /^n8n did not import it: .*ENOENT/)
})

test('a workflow that the command left out has a reason too', async () => {
  n8n.importing = () => {}
  assert.equal((await put('a', '', body('a', 1))).error, 'n8n did not import it, and does not say why')
})

test('a change is live, and what the file does not have stays', async () => {
  const w = n8n.make(body('a', 1))
  const { revision } = await listed('a')
  const want = body('a', 2, { name: 'Another', settings: { executionOrder: 'v1', timezone: 'UTC' }, tags: ['team'] })
  const { error, now, log } = await put('a', revision, want)
  assert.equal(error, undefined)
  assert.equal(log, '')
  assert.deepEqual(now, await listed('a'))
  assert.deepEqual(now.body, want)
  assert.equal(now.edited, false)
  assert.deepEqual(w.pinData, { Set: [{ json: { of: 'a person' } }] })
  assert.ok(!n8n.requests.some((r) => r.includes('publish') && r.startsWith('POST') && r.endsWith('unpublish')), 'the workflow was off for a moment')
})

test('a field that the file does not have stays as it is', async () => {
  const groups = [{ id: 'g', name: 'Group', nodeIds: ['a1'] }]
  n8n.make(body('a', 1, { tags: ['team'], nodeGroups: groups, settings: { timezone: 'UTC' } }))
  const { error, now } = await put('a', (await listed('a')).revision, { id: 'a', name: 'Workflow a', nodes: node(2), connections: {}, published: true })
  assert.equal(error, undefined)
  assert.deepEqual([now.body.tags, now.body.nodeGroups, now.body.settings, now.body.nodes], [['team'], groups, { timezone: 'UTC' }, node(2)])
  const off = await put('a', now.revision, { id: 'a', name: 'Workflow a', nodes: node(3), connections: {} })
  assert.deepEqual([off.error, off.now.body.published, off.now.body.nodes], [undefined, true, node(3)])
})

test('a setting that Git removed is gone, or an error says that it is not', async () => {
  n8n.make(body('a', 1, { settings: { timezone: 'UTC', errorWorkflow: 'b', executionOrder: 'v1' } }))
  const { error, now } = await put('a', (await listed('a')).revision, body('a', 1, { settings: { executionOrder: 'v1' } }))
  assert.deepEqual([error, now.body.settings], [undefined, { executionOrder: 'v1' }])
  const kept = await put('a', now.revision, body('a', 2, { settings: {} }))
  assert.equal(kept.error, 'n8n keeps the setting executionOrder, which the file does not have: give it a value there')
  assert.deepEqual(kept.now.body, body('a', 2))
  n8n.before = (method, path) => (path === '/workflows/a/publish' ? [409, { message: 'There is a conflict with one of the webhooks.' }] : undefined)
  const both = await put('a', kept.now.revision, body('a', 3, { settings: {} }))
  assert.equal(both.error, 'n8n says 409: There is a conflict with one of the webhooks.', 'why it is not live comes first')
})

test('a workflow is published and unpublished as its file says', async () => {
  n8n.make(body('a', 1))
  const off = await put('a', (await listed('a')).revision, body('a', 1, { published: false }))
  assert.equal(off.now.body.published, false)
  assert.equal(n8n.workflows.get('a').active, false)
  const on = await put('a', off.now.revision, body('a', 1))
  assert.deepEqual([on.error, on.now.body.published], [undefined, true])

  // A new name needs neither.
  n8n.requests = []
  const named = await put('a', on.now.revision, body('a', 1, { name: 'Another' }))
  await put('a', (await put('a', named.now.revision, body('a', 1, { published: false }))).now.revision, body('a', 1, { name: 'A third', published: false }))
  assert.deepEqual(n8n.requests.filter((r) => r.startsWith('POST')), ['POST /workflows/a/unpublish'])
})

test('what somebody changed since is not touched', async () => {
  const w = n8n.make(body('a', 1))
  const { revision } = await listed('a')
  n8n.save(w, { nodes: node('of a person') })
  const before = copy(w)
  const moved = 'somebody changed it in n8n at this moment'
  assert.equal((await put('a', revision, body('a', 2))).error, moved)
  assert.equal((await put('a', '', body('a', 2))).error, moved, 'one that was not there when the bridge looked')
  assert.deepEqual((await run('remove', [{ id: 'a', revision }])).out.results, [{ id: 'a', error: moved }])
  assert.deepEqual(w, before)
  w.isArchived = true
  assert.equal((await put('a', (await listed('b'))?.revision ?? 'x', body('a', 2))).error, moved)
  assert.equal((await put('gone', 'x', body('gone', 2))).error, moved)
  assert.ok(!n8n.workflows.has('gone'))
})

test('a version that n8n refuses to publish is saved, and the old one stays live', async () => {
  n8n.make(body('a', 1))
  const missing = body('a', 2)
  missing.nodes[0].credentials = { httpHeaderAuth: { id: 'missing', name: 'Stock' } }
  const { error, now } = await put('a', (await listed('a')).revision, missing)
  assert.equal(error, 'n8n says 400: Cannot publish workflow: Credential "Stock" no longer exists.')
  assert.deepEqual([now.body, now.edited], [body('a', 1), true])
  assert.deepEqual(now, await listed('a'))
  assert.deepEqual(n8n.workflows.get('a').nodes, missing.nodes)
})

test('a tag that n8n refuses does not keep a workflow from being live', async () => {
  n8n.make(body('a', 1))
  n8n.before = (method, path) => (method === 'POST' && path === '/tags' ? [403, { message: 'Forbidden' }] : undefined)
  const { error, now } = await put('a', (await listed('a')).revision, body('a', 2, { tags: ['new'] }))
  assert.equal(error, 'n8n says 403: Forbidden')
  assert.deepEqual(now.body, body('a', 2))
})

test('what n8n refuses is an error of that workflow alone', async () => {
  n8n.make(body('a', 1))
  n8n.make(body('b', 1))
  n8n.before = (method, path) => (method === 'PUT' && path === '/workflows/a' ? [400, { message: 'request/body/settings Unrecognized key: "x"' }] : undefined)
  const objects = (await listed()).map(({ id, revision }) => ({ id, revision, body: body(id, 2) }))
  const { code, out } = await run('put', objects)
  assert.equal(code, 0)
  assert.deepEqual(out.results.map((r) => [r.id, r.error, r.now?.body.nodes]), [
    ['a', 'n8n says 400: request/body/settings Unrecognized key: "x"', undefined], ['b', undefined, node(2)],
  ])
})

for (const [what, answer] of Object.entries({ 'the connection breaks': 'hang up', 'n8n has a fault': [500, {}] })) {
  test(`nothing is said of a workflow when ${what}, because it may be written`, async () => {
    n8n.make(body('a', 1))
    n8n.make(body('b', 1))
    const objects = (await listed()).map(({ id, revision }) => ({ id, revision, body: body(id, 2) }))
    n8n.before = (method, path) => (method === 'PUT' && path === '/workflows/a' ? answer : undefined)
    const { code, out, log } = await run('put', objects)
    assert.equal(code, 0)
    assert.deepEqual(out.results.map((r) => r.id), ['b'])
    assert.match(log, /^a: n8n /)
    n8n.before = (method, path) => (path === '/workflows/a/archive' ? answer : undefined)
    const gone = await run('remove', (await listed()).map(({ id, revision }) => ({ id, revision })))
    assert.deepEqual(gone.out.results, [{ id: 'b' }])
  })
}

test('what is there after a refusal is said, when the workflow was made or taken from the archive for it', async () => {
  n8n.make(body('b', 1)).isArchived = true
  n8n.before = (method, path) => (method === 'PUT' ? [400, { message: 'Group "x" references node ID "y"' }] : undefined)
  const { out } = await run('put', [{ id: 'a', revision: '', body: body('a', 1) }, { id: 'b', revision: '', body: body('b', 2) }])
  n8n.before = () => {}
  const there = await listed()
  for (const id of ['a', 'b']) {
    const { error, now } = out.results.find((r) => r.id === id)
    assert.equal(error, 'n8n says 400: Group "x" references node ID "y"')
    assert.deepEqual(now, there.find((o) => o.id === id))
  }
})

test('a workflow that n8n switches off because it cannot start is said to be off, and why', async () => {
  const settings = { executionOrder: 'v1', timezone: 'UTC' }
  for (const [what, before, after] of [
    ['a new version', {}, body('a', 2)],
    ['a new setting of the live version', {}, body('a', 1, { settings })],
    ['a setting that is taken out', { settings }, body('a', 1)],
    ['a workflow that was off', { published: false }, body('a', 1)],
  ]) {
    n8n.make(body('a', 1, before))
    const { revision } = await listed('a')
    n8n.down = true
    const { error, now } = await put('a', revision, after)
    n8n.down = false
    assert.equal(error, 'n8n says 400: Authorization failed - please check your credentials', what)
    assert.deepEqual(now, await listed('a'), what)
    assert.deepEqual(now.body, { ...after, published: false }, what)
    const again = await put('a', now.revision, after)
    assert.deepEqual([again.error, again.now.body], [undefined, after], what)
  }
})

test('a workflow that n8n switches off is said to be off also when it keeps a setting that the file does not have', async () => {
  n8n.make(body('a', 1, { settings: { executionOrder: 'v1', timezone: 'UTC' } }))
  const { revision } = await listed('a')
  n8n.down = true
  const { error, now } = await put('a', revision, body('a', 1, { settings: {} }))
  assert.match(error, /Authorization failed/)
  assert.deepEqual([now, now.body.settings], [await listed('a'), { executionOrder: 'v1' }])
})

test('an edit that comes with a refusal is not taken for what the call left', async () => {
  const w = n8n.make(body('a', 1))
  const settings = { executionOrder: 'v1', timezone: 'UTC' }
  for (const [want, ...edits] of [
    [body('a', 1), { nodes: node('of a person') }],
    [body('a', 1, { settings }), { settings: { executionOrder: 'v0' } }],
    // The save of the call, and one of a person after it.
    [body('a', 1, { settings }), { settings }, { nodes: node('of a person') }],
  ]) {
    n8n.save(w, { nodes: node(1), settings: { executionOrder: 'v1', timezone: 'DEFAULT' } })
    const known = (await listed('a')).revision
    n8n.before = (method) => {
      if (method !== 'PUT') return
      for (const edit of edits) n8n.save(w, edit)
      return [400, { message: 'no' }]
    }
    const { code, out, log } = await run('put', [{ id: 'a', revision: known, body: want }])
    assert.deepEqual([code, out.results, log], [0, [], 'a: somebody changed it in n8n at this moment\n'])
    n8n.before = () => {}
  }
})

test('one new file that n8n refuses does not keep the others out', async () => {
  const objects = Array.from({ length: 9 }, (_, i) => ({ id: `w${i}`, revision: '', body: body(`w${i}`, i) }))
  objects[3].body.nodes.push(objects[3].body.nodes[0])
  objects[7] = { id: 'w7.v2', revision: '', body: body('w7.v2', 7) }
  const { out } = await run('put', objects)
  assert.deepEqual(out.results.filter((r) => r.error).map((r) => [r.id, r.error]), [
    ['w3', 'n8n did not import it: Workflow structure is invalid. (duplicate_node_name): Duplicate node name "Set"'],
    ['w7.v2', 'n8n did not import it: Invalid workflow ids: w7.v2'],
  ])
  assert.deepEqual([...n8n.workflows.keys()].sort(), ['w0', 'w1', 'w2', 'w4', 'w5', 'w6', 'w8'])
})

test('the command is not run for ever when n8n refuses all files', async () => {
  n8n.fault = 'the database is locked'
  const { out } = await run('put', Array.from({ length: 40 }, (_, i) => ({ id: `w${i}`, revision: '', body: body(`w${i}`, i) })))
  assert.equal(n8n.requests.filter((r) => r === 'import:workflow').length, 16)
  for (const { error } of out.results) assert.match(error, /^n8n did not import it, or another new file with it: the database is locked$/)
})

test('a workflow that the key may not read does not hold up the others', async () => {
  n8n.make(body('b', 1))
  const { revision } = await listed('b')
  n8n.before = (method, path) => (path === '/workflows/a' ? [403, { message: 'Forbidden' }] : undefined)
  const { code, out } = await run('put', [{ id: 'a', revision: '', body: body('a', 1) }, { id: 'b', revision, body: body('b', 2) }])
  assert.equal(code, 0)
  assert.deepEqual(out.results.map((r) => [r.id, r.error, r.now?.body.nodes]), [['a', 'n8n says 403: Forbidden', undefined], ['b', undefined, node(2)]])
})

test('a setting that n8n takes and does not keep is in the log', async () => {
  n8n.make(body('a', 1))
  const { error, log } = await put('a', (await listed('a')).revision, body('a', 1, { settings: { executionOrder: 'v1', binaryMode: 'separate' } }))
  assert.equal(error, undefined)
  assert.equal(log, 'a: n8n does nothing with the setting binaryMode of the file\n')
})

test('a tag that is there twice, or with a space, is one tag', async () => {
  n8n.make(body('a', 1))
  const { error, now } = await put('a', (await listed('a')).revision, body('a', 1, { tags: ['new', ' team', 'new', 'team'] }))
  assert.deepEqual([error, now.body.tags], [undefined, ['new', 'team']])
})

test('a credential that n8n finds by its name is the one of this n8n', async () => {
  const withCredential = (id) => {
    const b = body('a', 1)
    b.nodes[0].credentials = { httpHeaderAuth: { id, name: 'Known' } }
    return b
  }
  const { error, now } = await put('a', '', withCredential('of another n8n'))
  assert.deepEqual([error, now.body], [undefined, withCredential('c1')])
})

// One limit of the driver is 200 times as short: they are half a minute and more. The other one stays, for a computer that is busy.
const module = (code) => `--import=data:text/javascript,${encodeURIComponent(code)}`
const shortRequest = module(`
const limit = AbortSignal.timeout.bind(AbortSignal)
AbortSignal.timeout = (time) => limit(time / 200)`)
const shortImport = module(`
import cp from 'node:child_process'
import { syncBuiltinESMExports } from 'node:module'
import { promisify } from 'node:util'
const real = promisify(cp.execFile)
cp.execFile = Object.assign(() => {}, { [promisify.custom]: (file, args, o) => real(file, args, { ...o, timeout: o.timeout / 200 }) })
syncBuiltinESMExports()`)

test('the driver ends when n8n or its command does not', async () => {
  n8n.make(body('a', 1))
  const { revision } = await listed('a')
  env.NODE_OPTIONS = shortRequest
  const never = new Promise(() => {})
  n8n.before = () => never
  const { code, log } = await run('list')
  assert.deepEqual([code, log], [1, 'n8n does not answer: The operation was aborted due to timeout\n'])

  env.NODE_OPTIONS = shortImport
  n8n.before = () => {}
  n8n.fault = never
  const { out } = await run('put', [{ id: 'b', revision: '', body: body('b', 1) }, { id: 'c', revision: '', body: body('c', 1) }, { id: 'a', revision, body: body('a', 2) }])
  assert.deepEqual(out.results.map((r) => [r.id, r.error]), [
    ['b', 'n8n did not import it, or another new file with it: it took more than 180 seconds'],
    ['c', 'n8n did not import it, or another new file with it: it took more than 180 seconds'], ['a', undefined],
  ])
  assert.ok(n8n.requests.filter((r) => r === 'import:workflow').length <= 1, 'it is not tried again')
})

test('nothing is said of a workflow that was written and cannot be read again', async () => {
  n8n.make(body('a', 1))
  const { revision } = await listed('a')
  let saved = false
  n8n.before = (method) => {
    if (method === 'PUT') saved = true
    else if (saved && method === 'GET') return [401, { message: 'unauthorized' }]
  }
  const { code, out, log } = await run('put', [{ id: 'a', revision, body: body('a', 2) }])
  assert.deepEqual([code, out.results], [0, []])
  assert.equal(log, 'a: n8n says 401: unauthorized\n')
})

test('a workflow that is deleted at that moment is one that somebody changed', async () => {
  n8n.make(body('a', 1))
  let looks = 0
  n8n.before = (method, path) => {
    if (path === '/workflows/a' && ++looks === 2) n8n.workflows.delete('a')
  }
  assert.equal((await put('a', '', body('a', 2))).error, 'somebody changed it in n8n at this moment')
})

test('a call for which n8n has no time is made again when it says', async () => {
  n8n.make(body('a', 1))
  const { revision } = await listed('a')
  const seen = new Set()
  n8n.before = (method, path) => {
    const first = !seen.has(method + path)
    seen.add(method + path)
    return first ? [429, { message: 'Too many requests' }, { 'Retry-After': '0' }] : undefined
  }
  const { error, now } = await put('a', revision, body('a', 2))
  assert.equal(error, undefined)
  assert.deepEqual(now.body, body('a', 2))

  n8n.requests = []
  n8n.before = () => [429, { message: 'Too many requests' }, { 'Retry-After': '1' }]
  const began = Date.now()
  const { code, log } = await run('list')
  assert.deepEqual([code, log], [1, 'n8n says 429: Too many requests\n'])
  assert.deepEqual(n8n.requests, Array(6).fill('GET /workflows'))
  assert.ok(Date.now() - began >= 5000, 'it waits as long as n8n says')
})

test('nothing is said of a workflow either when the answer to its publish is lost', async () => {
  n8n.make(body('a', 1))
  const { revision } = await listed('a')
  n8n.before = (method, path) => (path === '/workflows/a/publish' ? 'hang up' : undefined)
  assert.equal((await put('a', revision, body('a', 2))).id, undefined)
})

for (const [what, edit] of Object.entries({
  'an edit': (w) => n8n.save(w, { nodes: node('of a person') }),
  'a new name': (w) => n8n.save(w, { name: 'Of a person' }),
  'a new setting': (w) => n8n.save(w, { settings: { timezone: 'UTC' } }),
  'the archive': (w) => n8n.answer('POST', '/workflows/a/archive'),
  'the end of the workflow': () => n8n.workflows.delete('a'),
  'an unpublish': (w) => n8n.unpublish(w),
  'a tag': (w) => { w.tags = [n8n.tags[0]] },
})) {
  test(`${what} in the middle of a call is not taken for what the call left`, async () => {
    const w = n8n.make(body('a', 1))
    const { revision } = await listed('a')
    let saved = false, left
    n8n.before = (method, path) => {
      if (method === 'PUT' && path === '/workflows/a') saved = true
      else if (saved && method === 'GET' && path === '/workflows/a') {
        edit(w)
        left = copy(w)
      }
    }
    const { code, out, log } = await run('put', [{ id: 'a', revision, body: body('a', 2) }])
    assert.deepEqual([code, out.results], [0, []])
    assert.equal(log, 'a: somebody changed it in n8n at this moment\n')
    assert.deepEqual(w, left)
  })
}

test('an edit that was written over is in the log', async () => {
  const w = n8n.make(body('a', 1))
  const { revision } = await listed('a')
  n8n.before = (method, path) => {
    if (method === 'PUT' && path === '/workflows/a') n8n.save(w, { nodes: node('of a person') })
  }
  const { log } = await put('a', revision, body('a', 2))
  assert.match(log, /^a: an edit that was saved in n8n at this moment was written over/)
})

test('a removed workflow is archived, and comes back from there', async () => {
  n8n.make(body('a', 1))
  const { revision } = await listed('a')
  assert.deepEqual((await run('remove', [{ id: 'a', revision }, { id: 'gone', revision }])).out.results, [{ id: 'a' }, { id: 'gone' }])
  const w = n8n.workflows.get('a')
  assert.deepEqual([w.isArchived, w.active], [true, false])
  assert.equal(await listed('a'), undefined)
  assert.deepEqual((await run('remove', [{ id: 'a', revision }])).out.results, [{ id: 'a' }], 'it was archived already')

  const { error, now } = await put('a', '', body('a', 2))
  assert.equal(error, undefined)
  assert.deepEqual(now.body, body('a', 2))
  assert.equal(w.isArchived, false)
  assert.ok(!n8n.requests.includes('import:workflow'), 'it is there, and is not imported')
})

test('a verb that is none, and an input that is none, are errors', async () => {
  for (const [verb, want] of [['get', /the verb is list, put or remove, and not get/], ['toString', /and not toString/], ['put', /JSON/]]) {
    const { code, out, log } = await run(verb)
    assert.deepEqual([code, out], [1, ''])
    assert.match(log, want)
  }
})
