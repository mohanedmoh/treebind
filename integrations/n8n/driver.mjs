// The driver of n8n for the bridge of Treebind: node driver.mjs list|put|remove, with JSON in and out (docs/bridge.md, Write a driver).
//
// It runs in the image of n8n, beside n8n, and uses its public API. That API cannot create a workflow with the ID of the file, so a workflow that n8n
// does not have is created by the command `n8n import:workflow`, which needs the environment and the database of n8n.
import { execFile } from 'node:child_process'
import { createHash } from 'node:crypto'
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { setTimeout as sleep } from 'node:timers/promises'
import { isDeepStrictEqual, promisify } from 'node:util'

const url = process.env.N8N_URL ?? 'http://127.0.0.1:5678'
const keyFile = process.env.N8N_API_KEY_FILE ?? '/etc/n8n-api-key/key'
const page = 250
const requestTime = 30_000
const importTime = 180_000
// How often the command of n8n is run in one call at most, when it refuses files.
const imports = 16
// How often a call is made again that n8n had no time for, when its API has a limit of calls.
const repeats = 5

// Refused is an answer of n8n that says no. After any other error it is not known whether n8n did what it was asked.
class Refused extends Error {
  constructor(status, message) {
    super(message)
    this.status = status
  }
}

let key

async function api(method, path, body, left = repeats) {
  key ??= (await readFile(keyFile, 'utf8').catch(() => '')).trim()
  if (key === '') throw new Error(`there is no API key of n8n in ${keyFile}`)
  const answer = await fetch(`${url}/api/v1${path}`, {
    method,
    headers: { 'X-N8N-API-KEY': key, 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
    signal: AbortSignal.timeout(requestTime),
  }).catch((error) => { throw new Error(`n8n does not answer: ${error.cause?.code ?? error.message}`) })
  const text = await answer.text()
  if (answer.status === 429 && left > 0) {
    await sleep(1000 * Math.min(Number(answer.headers.get('retry-after') ?? 5) || 0, 60))
    return api(method, path, body, left - 1)
  }
  if (answer.status >= 400 && answer.status < 500) throw new Refused(answer.status, `n8n says ${answer.status}: ${said(text)}`)
  if (!answer.ok) throw new Error(`n8n says ${answer.status}`)
  return text === '' ? undefined : JSON.parse(text)
}

function said(text) {
  try {
    return JSON.parse(text).message ?? 'no reason'
  } catch {
    return 'no reason'
  }
}

const at = (id) => `/workflows/${encodeURIComponent(id)}`

// all reads every page of a list, by ID.
async function all(path) {
  const found = new Map()
  let cursor, pages = 0
  do {
    const next = await api('GET', `${path}${path.includes('?') ? '&' : '?'}limit=${page}${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ''}`)
    for (const one of next.data) found.set(one.id, one)
    cursor = next.nextCursor
    pages++
  } while (cursor)
  return { found, pages }
}

// workflows gives every workflow. The pages of n8n are counted from the start of the list, so when one is deleted between two pages, the next page
// begins one too late, and one that is there is in none. A list of more than one page is read until it has the same workflows twice.
async function workflows() {
  let before
  for (let tries = 0; tries < 6; tries++) {
    const { found, pages } = await all('/workflows?excludePinnedData=true')
    const ids = [...found.keys()].sort()
    if (pages === 1 || isDeepStrictEqual(ids, before)) return [...found.values()]
    before = ids
  }
  throw new Error('workflows are created and deleted all the time, and the list has no end')
}

const parts = ({ nodes, connections, nodeGroups }) => ({ nodes, connections, nodeGroups: nodeGroups ?? [] })

// state is what the bridge is told of a workflow. n8n has two versions of a published one: the live one, which the file has, and the one in the editor. Its
// name, its settings and its tags have no versions.
function state(w) {
  const published = w.activeVersionId != null
  if (published && !w.activeVersion) throw new Error(`n8n does not give the published version of ${w.id}`)
  const live = parts(published ? w.activeVersion : w)
  const tags = (w.tags ?? []).map((tag) => tag.name).sort()
  return {
    id: w.id,
    revision: revision(w),
    edited: published && !isDeepStrictEqual(live, parts(w)),
    body: { id: w.id, name: w.name, ...live, settings: w.settings ?? {}, tags, published },
  }
}

// revision is another one after every write. A save gives a new time, also one of the same. To publish a workflow or to tag it does not. When that is taken
// back the old revision is there again, and the workflow is as it was then.
function revision(w) {
  const tags = (w.tags ?? []).map((tag) => tag.name).sort()
  return createHash('sha256').update(JSON.stringify([w.updatedAt, w.versionId, w.activeVersionId, tags])).digest('hex').slice(0, 32)
}

async function list() {
  return { objects: (await workflows()).filter((w) => !w.isArchived).map(state) }
}

async function get(id) {
  return api('GET', at(id)).catch((error) => {
    if (error.status === 404) return undefined
    throw error
  })
}

let tagIDs

// tagID makes the tag when n8n has none of that name. Call it for one after the other. n8n takes away the space around a name.
async function tagID(text) {
  const name = text.trim()
  tagIDs ??= new Map([...(await all('/tags')).found.values()].map((tag) => [tag.name, tag.id]))
  if (!tagIDs.has(name)) tagIDs.set(name, (await api('POST', '/tags', { name })).id)
  return tagIDs.get(name)
}

const moved = 'somebody changed it in n8n at this moment'

// each makes a result of each object. One that ended in an error that leaves open what n8n did has none, and the bridge looks again.
async function each(objects, one) {
  const results = []
  for (const o of objects) {
    try {
      results.push({ id: o.id, ...(await one(o)) })
    } catch (error) {
      if (!(error instanceof Refused)) {
        console.error(`${o.id}: ${error.message}`)
        continue
      }
      results.push({ id: o.id, error: error.message })
    }
  }
  return { results }
}

const isObject = (value) => typeof value === 'object' && value !== null && !Array.isArray(value)
const isListOf = (is) => (value) => Array.isArray(value) && value.every(is)

// fields has what the fields of a file have to be. The first three have to be there.
const fields = {
  name: ['a text of 1 to 128 characters', (value) => typeof value === 'string' && value !== '' && value.length <= 128],
  nodes: ['a list of objects', isListOf(isObject)],
  connections: ['an object', isObject],
  nodeGroups: ['a list of objects', isListOf(isObject)],
  settings: ['an object', isObject],
  tags: ['a list of names', isListOf((tag) => typeof tag === 'string' && tag !== '')],
  published: ['true or false', (value) => typeof value === 'boolean'],
}

// wrong says why a file is no workflow. The command of n8n would stop at one, and import none of the others either.
function wrong(body) {
  for (const [name, [what, is]] of Object.entries(fields)) {
    const needed = ['name', 'nodes', 'connections'].includes(name)
    if (body[name] === undefined ? needed : !is(body[name])) return `${name} in its file has to be ${what}`
  }
}

async function put(objects) {
  const missing = new Map()
  for (const o of objects.filter((o) => o.revision === '' && !wrong(o.body))) {
    // One that n8n refuses to show is refused again below, as the only one.
    const there = await get(o.id).catch((error) => { if (!(error instanceof Refused)) throw error; return error })
    if (!there) missing.set(o.id, o)
  }
  const why = missing.size > 0 ? await create([...missing.values()]) : undefined
  return each(objects, async (o) => {
    const fault = wrong(o.body)
    if (fault) return { error: fault }
    let w = await get(o.id)
    if (missing.has(o.id)) {
      if (!w) return { error: why.get(o.id) ?? 'n8n did not import it, and does not say why' }
    } else if (o.revision === '') {
      // It is one that somebody archived, and that Git has again.
      if (!w?.isArchived) return { error: moved }
      await api('POST', `${at(o.id)}/unarchive`)
      w = await after(o.id)
    } else if (!w || revision(w) !== o.revision) {
      return { error: moved }
    }
    return write(o, w)
  })
}

// after is what a call left in n8n. A refusal to say so is none of the write before it.
async function after(id) {
  const w = await get(id).catch((error) => { throw new Error(error.message) })
  if (!w) throw new Error(moved)
  return w
}

// create has the command of n8n import workflows. They are not published. One run takes seconds and is enough for all, unless n8n refuses one of them:
// then it imports none, and does not say which one it is, so each half is tried. It gives why n8n refused a workflow, by ID.
async function create(objects) {
  const why = new Map()
  const waiting = [objects]
  for (let run = 0; run < imports && waiting.length > 0; run++) {
    const some = waiting.shift()
    const fault = await importing(some)
    if (!fault) continue
    const others = some.length > 1 ? ', or another new file with it' : ''
    for (const { id } of some) why.set(id, `n8n did not import it${others}: ${fault.reason}`)
    if (fault.late) break
    const half = Math.ceil(some.length / 2)
    if (some.length > 1) waiting.push(some.slice(0, half), some.slice(half))
  }
  return why
}

// importing runs the command once, and gives its fault.
async function importing(objects) {
  const dir = await mkdtemp(join(tmpdir(), 'treebind-'))
  try {
    for (const [i, { id, body: { name, nodes, connections, nodeGroups, settings } }] of objects.entries()) {
      await writeFile(join(dir, `${i}.json`), JSON.stringify({ id, name, nodes, connections, nodeGroups, settings }))
    }
    await promisify(execFile)('n8n', ['import:workflow', '--separate', `--input=${dir}`], { timeout: importTime, killSignal: 'SIGKILL', maxBuffer: 1 << 26 })
  } catch (error) {
    const lines = `${error.stdout ?? ''}\n${error.stderr ?? ''}`.split('\n').map((line) => line.trim()).filter(Boolean)
    for (const line of lines) console.error(line)
    if (error.killed) return { reason: `it took more than ${importTime / 1000} seconds`, late: true }
    return { reason: lines.at(-1) ?? error.message }
  } finally {
    await rm(dir, { recursive: true, force: true })
  }
}

// n8n adds the settings of a save to the ones that it has. These two are gone when they get this value, and the others can only get another one.
const forgets = ['timezone', 'errorWorkflow']
const forget = 'DEFAULT'

// write brings a workflow that n8n has to what the file says. It saves first and publishes that version then, because n8n also saves a version that it
// refuses to publish, and only the answer to a save says which one it is.
async function write({ id, revision: known, body }, before) {
  const { name, nodes, connections, nodeGroups } = body
  const dropped = Object.keys(before.settings ?? {}).filter((setting) => body.settings && !Object.hasOwn(body.settings, setting))
  const settings = { ...Object.fromEntries(dropped.filter((setting) => forgets.includes(setting)).map((setting) => [setting, forget])), ...body.settings }
  let saved
  try {
    saved = await api('PUT', `${at(id)}?publishIfActive=false`, { name, nodes, connections, nodeGroups, settings })
  } catch (error) {
    if (!(error instanceof Refused)) throw error
    return refusal(error, known, before, { ...before.settings, ...settings }, await after(id))
  }
  if (saved.versionCounter > before.versionCounter + 1) {
    console.error(`${id}: an edit that was saved in n8n at this moment was written over. The history of the workflow has it`)
  }
  const publish = body.published ?? before.activeVersionId != null
  let tags, refused
  try {
    if (publish && saved.activeVersionId !== saved.versionId) await api('POST', `${at(id)}/publish`, { versionId: saved.versionId })
    if (!publish && saved.activeVersionId != null) await api('POST', `${at(id)}/unpublish`)
    if (body.tags) {
      const ids = new Set()
      for (const tag of body.tags) ids.add(await tagID(tag))
      tags = [...ids].sort()
      await api('PUT', `${at(id)}/tags`, tags.map((tag) => ({ id: tag })))
    }
  } catch (error) {
    if (!(error instanceof Refused)) throw error
    refused = error.message
  }
  const now = await after(id)
  // What somebody did since is not what this call left. The time of the last write says nothing: n8n writes too, when it switches a workflow off that
  // cannot start.
  const same = ({ name, settings, versionId }) => [name, settings, versionId]
  const done = () => (now.activeVersionId ?? null) === (publish ? saved.versionId : null)
    && (!tags || isDeepStrictEqual((now.tags ?? []).map((tag) => tag.id).sort(), tags))
  if (!isDeepStrictEqual(same(now), same(saved)) || (!refused && !done())) throw new Error(moved)
  const kept = dropped.filter((setting) => Object.hasOwn(now.settings ?? {}, setting))
  if (kept.length > 0) refused ??= `n8n keeps the setting ${kept.join(', ')}, which the file does not have: give it a value there`
  const unused = Object.keys(body.settings ?? {}).filter((setting) => !isDeepStrictEqual(now.settings?.[setting], body.settings[setting]))
  if (unused.length > 0) console.error(`${id}: n8n does nothing with the setting ${unused.join(', ')} of the file`)
  return { now: state(now), error: refused }
}

// refusal is the result of a save that n8n refused. It is saved all the same when the published version did not start with its new settings, which are
// live at once. The workflow is off then.
function refusal(error, known, before, settings, now) {
  if (revision(now) !== revision(before)) {
    for (const setting of forgets) if (settings[setting] === forget) delete settings[setting]
    const saved = now.versionCounter === before.versionCounter + 1 && isDeepStrictEqual(now.settings, settings)
    if (!saved || isDeepStrictEqual(before.settings, settings)) throw new Error(moved)
  } else if (known !== '') {
    return { error: error.message }
  }
  // Also one that nobody touched is said, when it was made for this call or taken from the archive.
  return { now: state(now), error: error.message }
}

// remove archives a workflow, which ends it and keeps its runs. n8n deletes one only when a person does.
async function remove(objects) {
  return each(objects, async (o) => {
    const w = await get(o.id)
    if (!w || w.isArchived) return {}
    if (revision(w) !== o.revision) return { error: moved }
    await api('POST', `${at(o.id)}/archive`)
    return {}
  })
}

async function input() {
  let text = ''
  for await (const piece of process.stdin.setEncoding('utf8')) text += piece
  return JSON.parse(text).objects
}

try {
  const verb = process.argv.at(-1)
  const verbs = { list, put: async () => put(await input()), remove: async () => remove(await input()) }
  if (!Object.hasOwn(verbs, verb)) throw new Error(`the verb is list, put or remove, and not ${verb}`)
  process.stdout.write(JSON.stringify(await verbs[verb]()))
} catch (error) {
  console.error(error.message)
  process.exitCode = 1
}
