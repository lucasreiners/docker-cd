<template>
  <DialogRoot :open="visible" @update:open="emit('update:visible', $event)">
    <DialogPortal>
      <DialogOverlay class="ui-overlay" />
      <DialogContent
        v-bind="$attrs"
        class="ui-dialog"
        aria-modal="true"
        :aria-describedby="undefined"
        @open-auto-focus="opened"
        @close-auto-focus="closed"
      >
        <header class="ui-panel-header">
          <DialogTitle class="ui-panel-title">{{ header }}</DialogTitle>
          <DialogClose class="ui-close" aria-label="Close"><X :size="16" aria-hidden="true" /></DialogClose>
        </header>
        <div class="ui-panel-body"><slot /></div>
        <footer v-if="$slots.footer" class="ui-panel-footer"><slot name="footer" /></footer>
      </DialogContent>
    </DialogPortal>
  </DialogRoot>
</template>
<script setup lang="ts">
import { X } from 'lucide-vue-next'
import {
  DialogClose,
  DialogContent,
  DialogOverlay,
  DialogPortal,
  DialogRoot,
  DialogTitle,
} from 'reka-ui'

defineOptions({ inheritAttrs: false })
const props = withDefaults(
  defineProps<{ visible: boolean; header: string; restoreFocus?: boolean }>(),
  { restoreFocus: true },
)
const emit = defineEmits<{ 'update:visible': [value: boolean]; 'after-hide': [] }>()
// A parent that restores focus itself (to a row that may have been replaced)
// opts out of returning focus to the element that opened the panel.
function opened(event: Event) {
  const preferred = (event.target as HTMLElement | null)?.querySelector<HTMLElement>('[autofocus]')
  if (!preferred) return
  event.preventDefault()
  preferred.focus()
}
function closed(event: Event) {
  if (!props.restoreFocus) event.preventDefault()
  emit('after-hide')
}
</script>
