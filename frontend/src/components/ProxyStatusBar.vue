<script setup>
import { computed } from 'vue';
import { useI18n } from 'vue-i18n';

const props = defineProps({ proxies: { type: Array, required: true }, selected: String });
const { t } = useI18n();
const statuses = [
  ['', 'total', 'server', 'accent'],
  ['Running', 'running', 'play-circle', 'success'],
  ['Stopped', 'stopped', 'stop-circle', 'warning'],
  ['Error', 'error', 'exclamation-triangle', 'danger'],
];
const counts = computed(() => {
  const values = new Map([['', props.proxies.length]]);
  for (const { status } of props.proxies) {
    if (status) values.set(status, (values.get(status) || 0) + 1);
  }
  return values;
});
</script>

<template>
  <nav class="proxy-summary" :aria-label="t('control.byStatus')">
    <RouterLink custom v-slot="{ href, navigate }" v-for="[status, label, icon, tone] in statuses" :key="label"
      :to="{ path: '/control', query: status ? { status } : {} }"
      :replace="selected !== undefined">
      <a :href="href" @click="navigate" :aria-current="selected === status ? 'true' : null"
        :class="{ selected: selected === status }"
        :style="{ '--tone': 'var(--' + tone + ')' }">
        <i :class="'pi pi-' + icon" aria-hidden="true" />
        <span>{{ t('control.' + label) }}</span>
        <strong>{{ counts.get(status) || 0 }}</strong>
      </a>
    </RouterLink>
  </nav>
</template>

<style scoped>
.proxy-summary {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: .6rem;
}
a {
  display: flex;
  align-items: center;
  gap: .55rem;
  padding: .8rem;
  border-radius: .85rem;
  background: var(--bg-panel-item);
  border: 1px solid var(--border-soft);
  color: var(--text-secondary);
  font-size: .875rem;
}
a:hover, a.selected {
  border-color: var(--tone);
  background: color-mix(in srgb, var(--tone) 9%, var(--bg-surface));
}
a.selected { box-shadow: inset 0 -2px var(--tone); }
i { color: var(--tone); }
strong { margin-left: auto; font-size: 1.25rem; color: var(--text-primary); }
@media (min-width: 760px) {
  .proxy-summary { grid-template-columns: repeat(4, minmax(0, 1fr)); }
}
@media (max-width: 400px) {
  a { padding: .55rem .4rem; gap: .3rem; font-size: .8rem; }
}
</style>
