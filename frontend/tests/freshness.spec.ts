import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory, createRouter } from 'vue-router'
import FreshnessActions from '../src/components/FreshnessActions.vue'
import FreshnessDetails from '../src/components/FreshnessDetails.vue'
import StackTree from '../src/components/StackTree.vue'
import type { ContainerInfo, Instance, StackRecord } from '../src/services/api'
import { type RuntimeView, useConsoleStore } from '../src/store/console'
import { useFreshnessStore } from '../src/store/freshness'

const digest = (c: string) => `sha256:${c.repeat(64)}`
const container = (id: string, extra: Partial<ContainerInfo> = {}): ContainerInfo => ({
  id,
  name: id,
  service: id,
  image: 'nginx:stable',
  state: 'running',
  health: 'none',
  imageIdentity: {
    status: 'available',
    observedAt: '2026-10-23T12:00:00Z',
    source: 'container_image_inspect',
    imageId: `sha256:image-${id}`,
    reference: 'nginx:stable',
    platform: { os: 'linux', architecture: 'arm64', variant: 'v8' },
    repositoryDigests: [
      { repository: 'docker.io/library/nginx', digest: digest('a'), kind: 'index' },
    ],
    preferredRepositoryDigest: {
      repository: 'docker.io/library/nginx',
      digest: digest('a'),
      kind: 'index',
    },
    freshness: 'not_checked',
  },
  ...extra,
})
const future = () => new Date(Date.now() + 600_000).toISOString()
const record = (stack: string, c: ContainerInfo, result: Record<string, unknown>) => ({
  stack,
  containerId: c.id,
  imageId: c.imageIdentity?.imageId ?? '',
  reference: c.imageIdentity?.reference ?? '',
  targetDigest: c.imageIdentity?.preferredRepositoryDigest?.digest ?? '',
  targetPlatform: c.imageIdentity?.platform,
  result: {
    checkedAt: new Date().toISOString(),
    expiresAt: future(),
    stale: false,
    ...result,
  },
})
const snapshot = (results: unknown[], extra = {}) => ({
  checking: false,
  stack: '',
  total: results.length,
  completed: results.length,
  results,
  ...extra,
})

const fetchMock = vi.fn<typeof fetch>()
const wrappers: VueWrapper[] = []
let body: unknown
function support(enabled = true) {
  useConsoleStore().instance = { capabilities: { imageFreshness: enabled } } as Instance
}
const calls = () =>
  fetchMock.mock.calls.map(
    ([url, init]) => `${init?.method ?? 'GET'} ${new URL(String(url), 'http://x').pathname}`,
  )

beforeEach(() => {
  setActivePinia(createPinia())
  sessionStorage.clear()
  body = snapshot([])
  fetchMock.mockReset()
  fetchMock.mockImplementation(async (_url, init) =>
    init?.method === 'POST'
      ? Response.json({ status: 'checking' }, { status: 202 })
      : Response.json(body),
  )
  vi.stubGlobal('fetch', fetchMock)
})
afterEach(() => {
  for (const wrapper of wrappers.splice(0)) wrapper.unmount()
  useFreshnessStore().stop()
  document.body.innerHTML = ''
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

describe('freshness store', () => {
  it('stays silent on agents without the capability', async () => {
    support(false)
    const store = useFreshnessStore()
    store.start()
    await store.check()
    await store.cancel()
    expect(fetchMock).not.toHaveBeenCalled()
    expect(store.resultFor('apps/web', container('web'))).toBeUndefined()
    const w = mount(FreshnessActions)
    wrappers.push(w)
    expect(w.find('button').exists()).toBe(false)
  })

  it('applies a result only to the exact observed image', async () => {
    support()
    const web = container('web')
    body = snapshot([record('apps/web', web, { status: 'differs' })])
    const store = useFreshnessStore()
    await store.load()
    expect(store.differs('apps/web', web)).toBe(true)
    expect(store.differs('apps/other', web)).toBe(false)
    const identity = web.imageIdentity
    if (!identity) throw new Error('Fixture identity missing')
    for (const changed of [
      { ...identity, imageId: 'sha256:replaced' },
      { ...identity, reference: 'nginx:latest' },
      { ...identity, platform: { os: 'linux', architecture: 'amd64' } },
      {
        ...identity,
        preferredRepositoryDigest: { ...identity.repositoryDigests[0], digest: digest('b') },
      },
      { ...identity, preferredRepositoryDigest: undefined },
    ])
      expect(
        store.resultFor('apps/web', { ...web, imageIdentity: changed as typeof identity }),
      ).toBeUndefined()
    expect(store.resultFor('apps/web', { ...web, imageIdentity: undefined })).toBeUndefined()
    expect(store.resultFor('apps/web', { ...web, state: 'exited' })).toBeUndefined()
  })

  it('never reports stale, expired, unknown or failed evidence as a difference', async () => {
    support()
    const [stale, expired, unknown, failed] = ['a', 'b', 'c', 'd'].map((id) => container(id))
    body = snapshot([
      record('apps/web', stale, { status: 'differs', stale: true }),
      record('apps/web', expired, {
        status: 'differs',
        expiresAt: new Date(Date.now() - 1000).toISOString(),
      }),
      record('apps/web', unknown, {
        status: 'unknown',
        reason: 'platform_unavailable',
        stale: true,
      }),
      record('apps/web', failed, {
        status: 'failed',
        reason: 'registry_unavailable',
        stale: true,
        previous: { status: 'differs' },
      }),
    ])
    const store = useFreshnessStore()
    await store.load()
    for (const c of [stale, expired, unknown, failed])
      expect(store.differs('apps/web', c)).toBe(false)
    expect(store.resultFor('apps/web', expired)?.stale).toBe(true)
  })

  it('rejects malformed responses and treats the last result as stale while the agent is unreachable', async () => {
    support()
    const web = container('web')
    body = snapshot([record('apps/web', web, { status: 'differs' })])
    const store = useFreshnessStore()
    await store.load()
    for (const bad of [
      null,
      { checking: 'no', results: [] },
      snapshot([{ stack: 'apps/web', containerId: 'web', result: { status: 'outdated' } }]),
    ]) {
      body = bad
      await store.load()
      expect(store.error).toBe('Invalid freshness response')
      expect(store.resultFor('apps/web', web)?.status).toBe('differs')
      expect(store.differs('apps/web', web)).toBe(false)
    }
    fetchMock.mockImplementationOnce(async () =>
      Response.json({ error: 'Runtime unavailable' }, { status: 503 }),
    )
    await store.load()
    expect(store.error).toBe('Runtime unavailable')
    body = snapshot([record('apps/web', web, { status: 'differs' })])
    await store.load()
    expect(store.error).toBe('')
    expect(store.differs('apps/web', web)).toBe(true)
  })

  it('starts scoped and instance checks, refuses overlap, and cancels only a running check', async () => {
    support()
    const store = useFreshnessStore()
    await store.cancel()
    expect(fetchMock).not.toHaveBeenCalled()
    await store.check('apps/web')
    expect(calls()).toEqual(['POST /api/image-freshness/check', 'GET /api/image-freshness'])
    expect(fetchMock.mock.calls[0]?.[1]?.body).toBe('{"stack":"apps/web"}')
    await store.check()
    expect(fetchMock.mock.calls[2]?.[1]?.body).toBe('{}')
    body = snapshot([], { checking: true, total: 3, completed: 1 })
    await store.load()
    fetchMock.mockClear()
    await store.check()
    expect(fetchMock).not.toHaveBeenCalled()
    await store.cancel()
    expect(calls()).toEqual(['POST /api/image-freshness/cancel', 'GET /api/image-freshness'])
  })

  it('reports a rejected check without inventing a result', async () => {
    support()
    const store = useFreshnessStore()
    fetchMock.mockImplementationOnce(async () =>
      Response.json({ error: 'an image freshness check is already running' }, { status: 409 }),
    )
    await store.check()
    expect(store.error).toBe('an image freshness check is already running')
    expect(store.submitting).toBe(false)
    expect(store.snapshot.results).toEqual([])
  })

  it('polls quickly only while checking and pauses when the page is hidden', async () => {
    vi.useFakeTimers()
    support()
    body = snapshot([], { checking: true, total: 1, completed: 0 })
    const store = useFreshnessStore()
    store.start()
    await flushPromises()
    expect(fetchMock).toHaveBeenCalledTimes(1)
    body = snapshot([])
    await vi.advanceTimersByTimeAsync(1000)
    expect(fetchMock).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(29_000)
    expect(fetchMock).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(1000)
    expect(fetchMock).toHaveBeenCalledTimes(3)
    const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
    document.dispatchEvent(new Event('visibilitychange'))
    await vi.advanceTimersByTimeAsync(120_000)
    expect(fetchMock).toHaveBeenCalledTimes(3)
    visibility.mockReturnValue('visible')
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()
    expect(fetchMock).toHaveBeenCalledTimes(4)
    store.stop()
    await vi.advanceTimersByTimeAsync(120_000)
    expect(fetchMock).toHaveBeenCalledTimes(4)
    visibility.mockRestore()
  })
})

describe('freshness in the inventory', () => {
  const stack = (path: string): StackRecord => ({
    path,
    composeFile: 'compose.yaml',
    composeHash: 'hash',
    status: 'synced',
  })
  const view = (containers: ContainerInfo[]): RuntimeView => ({
    containers,
    loading: false,
    error: null,
    observedAt: '2026-10-23T12:00:00Z',
    stale: false,
  })
  async function render(observations: Record<string, RuntimeView>, url = '/stacks') {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/stacks', component: { template: '<div />' } },
        { path: '/stacks/:path+', name: 'stack-detail', component: { template: '<div />' } },
      ],
    })
    await router.push(url)
    await router.isReady()
    const wrapper = mount(StackTree, {
      attachTo: document.body,
      props: {
        stacks: Object.keys(observations).map(stack),
        runtimeFor: (path: string) => observations[path] ?? view([]),
      },
      global: { plugins: [router] },
    })
    wrappers.push(wrapper)
    await flushPromises()
    return { wrapper, router }
  }
  const row = (wrapper: VueWrapper, id: string) => wrapper.get(`[data-container="${id}"]`).text()

  it('keeps unchecked rows clean and labels each checked state without overclaiming', async () => {
    support()
    const ids = ['same', 'moved', 'old', 'blocked', 'down', 'busy', 'none']
    const [same, moved, old, blocked, down, busy, none] = ids.map((id) => container(id))
    body = snapshot([
      record('apps/web', same, { status: 'matches' }),
      record('apps/web', moved, { status: 'differs' }),
      record('apps/web', old, { status: 'differs', stale: true }),
      record('apps/web', blocked, {
        status: 'unknown',
        reason: 'registry_not_allowed',
        stale: true,
      }),
      record('apps/web', down, { status: 'failed', reason: 'registry_unavailable', stale: true }),
      record('apps/web', busy, { status: 'checking', stale: true }),
      record('apps/web', none, { status: 'not_checked' }),
    ])
    await useFreshnessStore().load()
    const { wrapper } = await render({
      'apps/web': view([same, moved, old, blocked, down, busy, none]),
    })
    await wrapper
      .findAll('button')
      .find((b) => b.text() === 'Show all 7 containers')
      ?.trigger('click')
    expect(row(wrapper, 'same')).toContain('Matches registry')
    expect(row(wrapper, 'moved')).toContain('Differs from registry')
    expect(row(wrapper, 'old')).toContain('Check stale')
    expect(row(wrapper, 'blocked')).toContain('Unknown')
    expect(row(wrapper, 'down')).toContain('Check failed')
    expect(row(wrapper, 'busy')).toContain('Checking…')
    expect(wrapper.get('[data-container="none"]').find('.freshness-badge').exists()).toBe(false)
    expect(wrapper.text()).not.toMatch(/outdated|out of date/i)
    expect(wrapper.get('.freshness-stack-count').attributes('aria-label')).toBe(
      '1 running images differ from registry',
    )
  })

  it('filters to stacks with a confirmed current difference and keeps the filter in the URL', async () => {
    support()
    const moved = container('moved'),
      old = container('old'),
      same = container('same')
    body = snapshot([
      record('apps/moved', moved, { status: 'differs' }),
      record('apps/old', old, { status: 'differs', stale: true }),
      record('apps/same', same, { status: 'matches' }),
    ])
    await useFreshnessStore().load()
    const { wrapper, router } = await render({
      'apps/moved': view([moved]),
      'apps/old': view([old]),
      'apps/same': view([same]),
    })
    const option = wrapper.get('option[value="outdated"]')
    expect(option.text()).toBe('Differs from registry')
    const select = wrapper
      .findAll('select')
      .find((s) => s.find('option[value="outdated"]').exists())
    if (!select) throw new Error('Filter missing')
    await select.setValue('outdated')
    await flushPromises()
    expect(wrapper.findAll('[data-container]').map((c) => c.attributes('data-container'))).toEqual([
      'moved',
    ])
    expect(router.currentRoute.value.query.filter).toBe('outdated')
    body = snapshot([record('apps/moved', moved, { status: 'matches' })])
    await useFreshnessStore().load()
    await flushPromises()
    expect(wrapper.findAll('[data-container]')).toHaveLength(0)
  })

  it('does not present a difference as current while the runtime observation is stale or failed', async () => {
    support()
    const moved = container('moved')
    body = snapshot([record('apps/web', moved, { status: 'differs' })])
    await useFreshnessStore().load()
    for (const unreliable of [{ stale: true }, { error: 'Container observation failed' }]) {
      const { wrapper } = await render({ 'apps/web': { ...view([moved]), ...unreliable } })
      expect(row(wrapper, 'moved')).toContain('Check stale')
      expect(row(wrapper, 'moved')).not.toContain('Differs from registry')
      expect(wrapper.find('.freshness-stack-count').exists()).toBe(false)
      wrapper.unmount()
      wrappers.length = 0
    }
  })

  it('offers no difference filter or indicators without the capability', async () => {
    support(false)
    const { wrapper } = await render({ 'apps/web': view([container('web')]) })
    expect(wrapper.find('option[value="outdated"]').exists()).toBe(false)
    expect(wrapper.find('.freshness-badge').exists()).toBe(false)
  })
})

describe('freshness inspection', () => {
  function details(c: ContainerInfo) {
    const w = mount(FreshnessDetails, { props: { stack: 'apps/web', container: c } })
    wrappers.push(w)
    return w
  }
  it('shows both identities, the compared platform and the check times for a difference', async () => {
    support()
    const web = container('web')
    body = snapshot([
      record('apps/web', web, {
        status: 'differs',
        checkedAt: '2026-10-23T12:05:00Z',
        runningDigest: digest('a'),
        registryDigest: digest('b'),
        runningKind: 'index',
        registryKind: 'index',
        runningManifest: digest('c'),
        registryManifest: digest('d'),
        platform: { os: 'linux', architecture: 'arm64', variant: 'v8' },
      }),
    ])
    await useFreshnessStore().load()
    const text = details(web).text()
    expect(text).toContain('Differs from registry')
    expect(text).toContain('Registry checked2026-10-23T12:05:00Z')
    expect(text).toContain(`Running repository identity (index)${digest('a')}`)
    expect(text).toContain(`Registry target (index)${digest('b')}`)
    expect(text).toContain('Compared platformlinux/arm64/v8')
    expect(text).toContain(`Running platform manifest${digest('c')}`)
    expect(text).toContain(`Registry platform manifest${digest('d')}`)
  })

  it('explains a failed recheck and keeps the previous result marked stale', async () => {
    support()
    const web = container('web')
    body = snapshot([
      record('apps/web', web, {
        status: 'failed',
        reason: 'registry_rate_limited',
        stale: true,
        retryAt: '2026-10-23T13:00:00Z',
        previous: { status: 'differs' },
        previousCheckedAt: '2026-10-23T11:00:00Z',
      }),
    ])
    await useFreshnessStore().load()
    const text = details(web).text()
    expect(text).toContain('Check failed')
    expect(text).toContain('Registry rate limit reached')
    expect(text).toContain('Retry after2026-10-23T13:00:00Z')
    expect(text).toContain('Last successful check 2026-10-23T11:00:00Z: differed from registry')
    expect(text).toContain('stale')
    expect(text).not.toContain('Differs from registry')
  })

  it('starts a check for the inspected stack and shows progress with cancel at instance scope', async () => {
    support()
    const w = details(container('web'))
    expect(w.text()).toContain('Not checked')
    await w.get('button').trigger('click')
    await flushPromises()
    expect(fetchMock.mock.calls[0]?.[1]?.body).toBe('{"stack":"apps/web"}')
    body = snapshot([], { checking: true, total: 4, completed: 1, stack: 'apps/web' })
    await useFreshnessStore().load()
    const actions = mount(FreshnessActions)
    wrappers.push(actions)
    expect(actions.get('[role="status"]').text()).toBe('Checking 1/4 images · apps/web')
    expect(actions.get('button').attributes('disabled')).toBeDefined()
    fetchMock.mockClear()
    await actions
      .findAll('button')
      .find((b) => b.text() === 'Cancel check')
      ?.trigger('click')
    await flushPromises()
    expect(calls()[0]).toBe('POST /api/image-freshness/cancel')
  })
})
