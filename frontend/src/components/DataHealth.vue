<script setup>
import { useI18n } from 'vue-i18n';
import { computed } from 'vue';
const props = defineProps({ failed: Boolean, busy: Boolean, lastSuccess: Date, live: { default: undefined }, polling: Boolean });
defineEmits(['refresh']);
const { t, locale } = useI18n();
const message = computed(() => {
  if (props.failed) return 'workspace.stale';
  if (props.busy && !props.lastSuccess) return 'workspace.refreshing';
  if (props.live === null) return 'workspace.connecting';
  if (props.live === false) return props.polling ? 'workspace.polling' : 'workspace.reconnecting';
  return props.live ? 'workspace.live' : 'workspace.ready';
});
</script>
<template>
  <div class="data-health" :class="{ 'data-health--stale': failed || live === false }" role="status">
    <i :class="busy || (live === null && !failed) ? 'pi pi-spin pi-spinner' : failed || live === false ? 'pi pi-exclamation-circle' : 'pi pi-check-circle'" aria-hidden="true" />
    <span>{{ t(message) }}</span>
    <time v-if="lastSuccess" :datetime="lastSuccess.toISOString()">{{ t('workspace.lastSuccess') }} {{ lastSuccess.toLocaleTimeString(locale) }}</time>
    <button type="button" class="workspace-action" :disabled="busy" @click="$emit('refresh')">{{ t('workspace.retry') }}</button>
  </div>
</template>
