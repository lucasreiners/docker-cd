<template>
  <section class="freshness-details" aria-label="Registry comparison">
    <FreshnessBadge v-if="store.supported" :stack="stack" :container="container" />
    <span v-else>Not checked</span>
    <p v-if="result?.reason">{{ freshnessReason(result.reason) }}</p>
    <dl v-if="result && result.status !== 'not_checked'" class="inventory-inspection-data">
      <div v-if="validTime(result.checkedAt)"><dt>Registry checked</dt><dd>{{ result.checkedAt }}</dd></div>
      <div v-if="validTime(result.expiresAt)"><dt>Valid until</dt><dd>{{ result.expiresAt }}{{ result.stale ? ' · stale' : '' }}</dd></div>
      <div v-if="result.retryAt"><dt>Retry after</dt><dd>{{ result.retryAt }}</dd></div>
      <div v-if="result.runningDigest"><dt>Running repository identity ({{ result.runningKind }})</dt><dd><code>{{ result.runningDigest }}</code></dd></div>
      <div v-if="result.registryDigest"><dt>Registry target ({{ result.registryKind }})</dt><dd><code>{{ result.registryDigest }}</code></dd></div>
      <div v-if="result.platform"><dt>Compared platform</dt><dd>{{ result.platform.os }}/{{ result.platform.architecture }}{{ result.platform.variant ? `/${result.platform.variant}` : '' }}</dd></div>
      <div v-if="result.runningManifest"><dt>Running platform manifest</dt><dd><code>{{ result.runningManifest }}</code></dd></div>
      <div v-if="result.registryManifest"><dt>Registry platform manifest</dt><dd><code>{{ result.registryManifest }}</code></dd></div>
    </dl>
    <p v-if="result?.previous" class="inventory-warning">Last successful check {{ result.previousCheckedAt }}: {{ result.previous.status === 'differs' ? 'differed from registry' : 'matched registry' }}. This previous result is stale.</p>
    <FreshnessActions :stack="stack" />
  </section>
</template>
<script setup lang="ts">
import { computed } from 'vue'
import type { ContainerInfo } from '../services/api'
import { freshnessReason, useFreshnessStore } from '../store/freshness'
import FreshnessActions from './FreshnessActions.vue'
import FreshnessBadge from './FreshnessBadge.vue'

const props = defineProps<{ stack: string; container: ContainerInfo }>()
const store = useFreshnessStore()
const result = computed(() => store.resultFor(props.stack, props.container))
const validTime = (value: string) => Date.parse(value) > 0
</script>
