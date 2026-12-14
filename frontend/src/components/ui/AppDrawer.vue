<template>
  <DialogRoot :open="visible" @update:open="emit('update:visible', $event)">
    <DialogPortal>
      <DialogOverlay class="ui-overlay" />
      <DialogContent
        v-bind="$attrs"
        :class="['ui-drawer', `ui-drawer--${position}`]"
        aria-modal="true"
        :aria-describedby="undefined"
        @open-auto-focus="opened"
        @close-auto-focus="closed"
      >
        <header class="ui-panel-header">
          <DialogTitle v-if="!label" class="ui-panel-title">{{ header }}</DialogTitle>
          <template v-else>
            <DialogTitle class="sr-only">{{ label }}</DialogTitle>
            <h2 class="ui-panel-title" aria-hidden="true">{{ header }}</h2>
          </template>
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
  defineProps<{
    visible: boolean
    header: string
    /** Accessible name when it should say more than the visible header. */
    label?: string
    position?: 'left' | 'right'
    restoreFocus?: boolean
  }>(),
  { position: 'left', restoreFocus: true },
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
