<template>
  <div class="surface operations-table">
    <div v-if="!records.length" class="empty-state">
      <h3>No operations recorded</h3>
      <p>Repository checks, deployments and image updates will appear here.</p>
    </div>
    <template v-else>
      <table class="data-table">
        <thead>
          <tr>
            <th scope="col">Operation</th>
            <th scope="col">Result</th>
            <th scope="col" class="secondary-column">Trigger</th>
            <th scope="col" class="secondary-column">Started</th>
            <th scope="col" class="secondary-column">Duration</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="data in visible" :key="data.id">
            <td>
              <button class="resource-link" :data-operation-id="data.id" @click="consoleStore.inspect(data.id)">
                {{ names[data.kind] || data.kind }}<ArrowUpRight :size="12" />
              </button>
              <p class="cell-subtitle">{{ data.stack || 'Instance-wide' }}</p>
              <router-link class="text-link" :to="`/operations/${encodeURIComponent(data.id)}`" :aria-label="`Open full operation ${data.id}`">Full record →</router-link>
            </td>
            <td><StatusBadge :status="data.status" /></td>
            <td class="secondary-column"><span class="tag">{{ data.trigger }}</span></td>
            <td class="secondary-column"><RelativeTime :value="data.startedAt" /></td>
            <td class="secondary-column">{{ duration(data) }}</td>
          </tr>
        </tbody>
      </table>
      <nav v-if="records.length > sizes[0]" class="data-table-pagination" aria-label="Operation pages">
        <span>{{ first + 1 }}–{{ Math.min(first + size, records.length) }} of {{ records.length }}</span>
        <label>Rows <select v-model.number="size" aria-label="Rows per page"><option v-for="n in sizes" :key="n" :value="n">{{ n }}</option></select></label>
        <button type="button" class="button button-quiet" :disabled="page === 0" @click="page--">Previous</button>
        <button type="button" class="button button-quiet" :disabled="first + size >= records.length" @click="page++">Next</button>
      </nav>
    </template>
  </div>
</template>
<script setup lang="ts">
import { ArrowUpRight } from 'lucide-vue-next'
import { computed, ref, watch } from 'vue'
import type { Operation } from '../services/api'
import { useConsoleStore } from '../store/console'
import RelativeTime from './RelativeTime.vue'
import StatusBadge from './StatusBadge.vue'

const props = defineProps<{ records: Operation[] }>()
const sizes = [20, 50, 100]
const size = ref(sizes[0]),
  page = ref(0)
const first = computed(() => page.value * size.value)
const visible = computed(() => props.records.slice(first.value, first.value + size.value))
watch([size, () => props.records.length], () => {
  page.value = Math.min(page.value, Math.max(0, Math.ceil(props.records.length / size.value) - 1))
})
const consoleStore = useConsoleStore()
const names: Record<string, string> = {
  webhook: 'Webhook delivery',
  deployment: 'Stack deployment',
  image_update: 'Image update',
  refresh: 'Repository check',
  action: 'Stack action',
  removal: 'Stack removal',
}
function duration(operation: Operation) {
  if (!operation.finishedAt) return 'In progress'
  const seconds = Math.max(
    0,
    Math.round((Date.parse(operation.finishedAt) - Date.parse(operation.startedAt)) / 1000),
  )
  return seconds < 60 ? `${seconds}s` : `${Math.floor(seconds / 60)}m ${seconds % 60}s`
}
</script>
