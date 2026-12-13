<template>
  <span v-if="store.supported" class="freshness-actions">
    <button :class="compact ? 'inventory-icon-link' : 'button'" type="button" :disabled="store.submitting || store.snapshot.checking" :title="stack ? `Read-only image check for ${stack}` : 'Read-only image check for all managed stacks'" @click="store.check(stack)"><RefreshCw v-if="compact" :size="15" aria-hidden="true" /><span :class="compact ? 'inventory-sr-only' : undefined">{{ stack ? 'Check images' : 'Check image freshness' }}</span></button>
    <template v-if="!stack && store.snapshot.checking"><span role="status">Checking {{ store.snapshot.completed }}/{{ store.snapshot.total }} images{{ store.snapshot.stack ? ` · ${store.snapshot.stack}` : '' }}</span><button class="text-link" :disabled="store.submitting" @click="store.cancel()">Cancel check</button></template>
    <span v-if="!stack && store.error" role="alert" class="text-error">{{ store.error }} <button class="text-link" @click="store.load()">Refresh check status</button></span>
  </span>
</template>
<script setup lang="ts">
import { RefreshCw } from 'lucide-vue-next'
import { useFreshnessStore } from '../store/freshness'

defineProps<{ stack?: string; compact?: boolean }>()
const store = useFreshnessStore()
</script>
<style scoped>
.freshness-actions { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 8px; font-size: 12px; }
</style>
