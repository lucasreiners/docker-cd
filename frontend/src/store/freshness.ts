import { defineStore } from 'pinia'
import { computed, onScopeDispose, ref } from 'vue'
import { type ContainerInfo, requestJSON } from '../services/api'
import { useConsoleStore } from './console'

export interface ImageComparison {
  status: 'not_checked' | 'checking' | 'matches' | 'differs' | 'unknown' | 'failed'
  reason?: string
  repository?: string
  runningDigest?: string
  registryDigest?: string
  runningKind?: string
  registryKind?: string
  runningManifest?: string
  registryManifest?: string
  platform?: { os: string; architecture: string; variant?: string }
  retryAt?: string
}
export interface FreshnessResult extends ImageComparison {
  checkedAt: string
  expiresAt: string
  stale: boolean
  previous?: ImageComparison
  previousCheckedAt?: string
}
interface FreshnessRecord {
  stack: string
  containerId: string
  imageId: string
  reference: string
  targetDigest: string
  targetPlatform?: { os: string; architecture: string; variant?: string }
  result: FreshnessResult
}
interface Snapshot {
  checking: boolean
  stack: string
  total: number
  completed: number
  results: FreshnessRecord[]
}
const labels: Record<string, string> = {
  running_identity_unavailable: 'Running image identity is unavailable',
  runtime_unavailable: 'Runtime observation is unavailable',
  registry_not_allowed: 'Registry is not allowed by instance configuration',
  registry_access_blocked: 'Registry endpoint or redirect is blocked by policy',
  credentials_unavailable: 'Registry credentials could not be loaded on the server',
  registry_authentication_failed: 'Registry authentication or permission denied',
  registry_rate_limited: 'Registry rate limit reached; retry after the indicated time',
  registry_reference_not_found: 'Image reference was not found in the registry',
  running_manifest_unavailable: 'The registry no longer provides the running image manifest',
  registry_unavailable: 'Registry metadata could not be read',
  platform_unavailable: 'No unique matching platform could be established',
  unsupported_manifest: 'Registry manifest format is unsupported',
  metadata_limit_exceeded: 'Registry metadata exceeded the size limit',
  check_timed_out: 'Registry check timed out',
  check_cancelled: 'Registry check was cancelled',
  unsupported_reference: 'This image reference cannot be checked',
  incomparable_identity: 'Running and registry identities cannot be compared',
}
export const freshnessReason = (reason?: string) => labels[reason || ''] || 'Comparison unavailable'

export const useFreshnessStore = defineStore('freshness', () => {
  const consoleStore = useConsoleStore()
  const supported = computed(() => consoleStore.instance?.capabilities.imageFreshness === true)
  const snapshot = ref<Snapshot>({
    checking: false,
    stack: '',
    total: 0,
    completed: 0,
    results: [],
  })
  const submitting = ref(false),
    error = ref(''),
    now = ref(Date.now())
  const records = computed(
    () => new Map(snapshot.value.results.map((r) => [`${r.stack}\0${r.containerId}`, r])),
  )
  let timer: ReturnType<typeof setTimeout> | undefined
  let flight: Promise<void> | undefined
  let active = false
  function schedule() {
    if (timer) clearTimeout(timer)
    if (active && document.visibilityState !== 'hidden' && supported.value)
      timer = setTimeout(() => void load(), snapshot.value.checking ? 1000 : 30000)
  }
  async function load() {
    if (!supported.value) return
    if (flight) return flight
    flight = (async () => {
      try {
        const next = await requestJSON<Snapshot>('/api/image-freshness')
        if (
          !next ||
          typeof next.checking !== 'boolean' ||
          !Array.isArray(next.results) ||
          next.results.length > 4096 ||
          next.results.some(
            (r) =>
              !r ||
              typeof r.stack !== 'string' ||
              typeof r.containerId !== 'string' ||
              !r.result ||
              !['not_checked', 'checking', 'matches', 'differs', 'unknown', 'failed'].includes(
                r.result.status,
              ),
          )
        )
          throw new Error('Invalid freshness response')
        snapshot.value = next
        error.value = ''
      } catch (e) {
        error.value = e instanceof Error ? e.message : 'Freshness checks unavailable'
      } finally {
        now.value = Date.now()
        flight = undefined
        schedule()
      }
    })()
    return flight
  }
  async function check(stack?: string) {
    if (!supported.value || submitting.value || snapshot.value.checking) return
    submitting.value = true
    try {
      await requestJSON('/api/image-freshness/check', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(stack ? { stack } : {}),
      })
      // Await any older observation before asking for the accepted job state.
      if (flight) await flight
      await load()
    } catch (e) {
      error.value = e instanceof Error ? e.message : 'Image check could not start'
    } finally {
      submitting.value = false
    }
  }
  async function cancel() {
    if (!snapshot.value.checking || submitting.value) return
    submitting.value = true
    try {
      await requestJSON('/api/image-freshness/cancel', { method: 'POST' })
      if (flight) await flight
      await load()
    } catch (e) {
      error.value = e instanceof Error ? e.message : 'Could not cancel image check'
    } finally {
      submitting.value = false
    }
  }
  function resultFor(stack: string, container: ContainerInfo): FreshnessResult | undefined {
    const record = records.value.get(`${stack}\0${container.id}`),
      i = container.imageIdentity
    if (
      !record ||
      container.state !== 'running' ||
      record.imageId !== (i?.imageId || '') ||
      record.reference !== (i?.reference || '') ||
      record.targetDigest !== (i?.preferredRepositoryDigest?.digest || '') ||
      ['os', 'architecture', 'variant'].some(
        (k) =>
          (record.targetPlatform?.[k as keyof NonNullable<typeof record.targetPlatform>] || '') !==
          (i?.platform?.[k as keyof NonNullable<typeof i.platform>] || ''),
      )
    )
      return undefined
    const value = record.result
    return {
      ...value,
      stale:
        value.stale ||
        !!error.value ||
        (['matches', 'differs'].includes(value.status) && Date.parse(value.expiresAt) <= now.value),
    }
  }
  function differs(stack: string, container: ContainerInfo) {
    const result = resultFor(stack, container)
    return result?.status === 'differs' && !result.stale
  }
  const visibility = () => {
    now.value = Date.now()
    if (document.visibilityState !== 'hidden') void load()
    else if (timer) clearTimeout(timer)
  }
  function start() {
    if (active) return
    active = true
    document.addEventListener('visibilitychange', visibility)
    void load()
  }
  function stop() {
    active = false
    if (timer) clearTimeout(timer)
    document.removeEventListener('visibilitychange', visibility)
  }
  onScopeDispose(stop)
  return {
    supported,
    snapshot,
    submitting,
    error,
    load,
    check,
    cancel,
    resultFor,
    differs,
    start,
    stop,
  }
})
