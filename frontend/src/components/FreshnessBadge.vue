<template>
  <span v-if="store.supported && (!quiet || (result && result.status !== 'not_checked'))" class="freshness-badge" :class="tone" :title="detail">
    <LoaderCircle v-if="result?.status === 'checking'" :size="12" class="inventory-spin" aria-hidden="true" />
    <ArrowUpCircle v-else-if="result?.status === 'differs' && !result.stale" :size="12" aria-hidden="true" />
    <Check v-else-if="result?.status === 'matches' && !result.stale" :size="12" aria-hidden="true" />
    <CircleHelp v-else :size="12" aria-hidden="true" /><span :class="{ 'inventory-sr-only': quiet }">{{ label }}</span>
  </span>
</template>
<script setup lang="ts">
import { ArrowUpCircle, Check, CircleHelp, LoaderCircle } from 'lucide-vue-next'
import { computed } from 'vue'
import type { ContainerInfo } from '../services/api'
import { freshnessReason, useFreshnessStore } from '../store/freshness'

const props = defineProps<{
  stack: string
  container: ContainerInfo
  quiet?: boolean
  runtimeStale?: boolean
}>()
const store = useFreshnessStore()
const result = computed(() => {
  const r = store.resultFor(props.stack, props.container)
  return r && props.runtimeStale ? { ...r, stale: true } : r
})
const label = computed(() => {
  const r = result.value
  if (!r) return 'Not checked'
  if (r.status === 'checking') return 'Checking…'
  if (r.status === 'failed') return 'Check failed'
  if (r.status === 'unknown') return 'Unknown'
  if (r.stale) return 'Check stale'
  return r.status === 'matches'
    ? 'Matches registry'
    : r.status === 'differs'
      ? 'Differs from registry'
      : 'Not checked'
})
const tone = computed(() =>
  result.value?.stale
    ? 'muted'
    : result.value?.status === 'differs'
      ? 'text-warning'
      : result.value?.status === 'matches'
        ? 'text-success'
        : 'muted',
)
const detail = computed(() =>
  result.value?.reason
    ? freshnessReason(result.value.reason)
    : result.value?.status !== 'checking' &&
        result.value?.checkedAt &&
        Date.parse(result.value.checkedAt) > 0
      ? `Compared registry metadata at ${result.value.checkedAt}. Different does not imply chronologically older.`
      : 'Read-only registry comparison has not been performed.',
)
</script>
<style scoped>
.freshness-badge { display: inline-flex; align-items: center; gap: 4px; font: 11px var(--font-sans); white-space: nowrap; }
.text-warning { color: var(--warning-text, #a15c00); }
</style>
