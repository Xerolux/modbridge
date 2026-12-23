<script setup>
import SearchField from '../components/SearchField.vue';
import PageState from '../components/PageState.vue';
import DataHealth from '../components/DataHealth.vue';
import { computed, ref, onMounted, onUnmounted, watch, nextTick } from 'vue';
import { useEventSource } from '../utils/eventSource';
import axios from '../axios.js';
import { useRoute } from 'vue-router';
import { formatDateTime } from '../utils/helpers';
import { useI18n } from 'vue-i18n';

const logs = ref([]);
const search = ref('');
const loadError = ref(false);
const lastSuccess = ref(null);
let disposed = false;
const route = useRoute();
const levels = ['ERROR', 'WARN', 'INFO', 'DEBUG'];
const level = ref('');
watch(() => route.query.level, value => {
  level.value = levels.includes(value) ? value : '';
}, { immediate: true });
const source = ref('');
const logSource = log => log.proxy_id || 'SYSTEM';
const sources = computed(() => [...new Set([...logs.value.map(logSource), source.value].filter(Boolean))].sort());
const filteredLogs = computed(() => {
  const q = search.value.trim().toLowerCase();
  return logs.value.filter(log =>
    (!level.value || log.level === level.value) &&
    (!source.value || logSource(log) === source.value) &&
    (!q || [log.timestamp, log.level, logSource(log), log.message].some(value => value?.toLowerCase().includes(q)))
  );
});
const clearFilters = () => {
  search.value = level.value = source.value = '';
};
const { t, locale } = useI18n();
const isConnected = ref(null);
const autoScroll = ref(localStorage.getItem('logsAutoScroll') !== 'false');
const logsContainer = ref(null);
const loadingInitial = ref(true);
let disconnectFn = null;
let unwatchData = null;
let unwatchConnected = null;
let pendingLogs = [];
let logBatchFrame = null;

const MAX_LOG_ENTRIES = 500;

const trimLogs = (items) => items.length > MAX_LOG_ENTRIES ? items.slice(-MAX_LOG_ENTRIES) : items;

const scheduleLogFlush = () => {
  if (logBatchFrame) return;
  logBatchFrame = requestAnimationFrame(() => {
    logs.value = trimLogs([...logs.value, ...pendingLogs]);
    pendingLogs = [];
    logBatchFrame = null;
  });
};

const toggleAutoScroll = () => {
  localStorage.setItem('logsAutoScroll', autoScroll.value.toString());
};

const fetchInitialLogs = async () => {
  if (disposed) return;
  loadingInitial.value = true;
  loadError.value = false;
  try {
    const res = await axios.get('/api/logs');
    if (disposed) return;
    logs.value = trimLogs(res.data || []);
    lastSuccess.value = new Date();
  } catch (e) {
    if (!disposed) loadError.value = true;
  } finally {
    loadingInitial.value = false;
  }
};

onMounted(async () => {
  await fetchInitialLogs();
  if (disposed) return;

  const { data, disconnect, isConnected: connected } = useEventSource('/api/logs/stream');
  disconnectFn = disconnect;

  unwatchConnected = watch(connected, (val) => { isConnected.value = val; if (val && !disposed) fetchInitialLogs(); }, { immediate: true });

  unwatchData = watch(data, (eventData) => {
    if (!eventData) return;
    if (Array.isArray(eventData)) {
      pendingLogs = [];
      logs.value = trimLogs(eventData);
    } else {
      pendingLogs.push(eventData);
      if (pendingLogs.length > MAX_LOG_ENTRIES) pendingLogs.shift();
      scheduleLogFlush();
    }
  });
});

onUnmounted(() => {
  disposed = true;
  if (unwatchData) unwatchData();
  if (unwatchConnected) unwatchConnected();
  if (logBatchFrame) cancelAnimationFrame(logBatchFrame);
  if (disconnectFn) disconnectFn();
});

watch([filteredLogs, autoScroll], ([newVal]) => {
  if (autoScroll.value && logsContainer.value && newVal.length > 0) {
    nextTick(() => {
      if (logsContainer.value) logsContainer.value.scrollTop = logsContainer.value.scrollHeight;
    });
  }
});
</script>

<template>
  <div class="p-2 sm:p-4 flex flex-col gap-4 w-full">

    <DataHealth :failed="loadError" :busy="loadingInitial" :last-success="lastSuccess" :live="isConnected" @refresh="fetchInitialLogs" />
    <section class="glass-hero p-4 sm:p-5">
      <div class="relative z-[1] space-y-4">
        <div class="flex flex-wrap items-center gap-3">
          <h1 class="text-2xl font-bold text-[var(--text-primary)]">{{ t('logs.title') }}</h1>
          <span class="text-sm text-[var(--text-secondary)] tabular-nums">{{ filteredLogs.length }} / {{ logs.length }}</span>
          <button type="button" class="logs-ctrl-btn ml-auto" :aria-pressed="autoScroll"
            :class="{ 'logs-ctrl-btn--active': autoScroll }"
            @click="autoScroll = !autoScroll; toggleAutoScroll()"
            :title="autoScroll ? t('logs.autoScrollDisable') : t('logs.autoScrollEnable')">
            <i class="pi pi-arrow-down" aria-hidden="true"></i>
            {{ t('logs.autoScroll') }}
          </button>
        </div>
        <div class="log-filters">
          <SearchField v-model="search" />
          <select v-model="level" class="workspace-search" :aria-label="t('logs.allLevels')">
            <option value="">{{ t('logs.allLevels') }}</option>
            <option v-for="item in levels" :key="item">{{ item }}</option>
          </select>
          <select v-model="source" class="workspace-search" :aria-label="t('logs.allSources')">
            <option value="">{{ t('logs.allSources') }}</option>
            <option v-for="item in sources" :key="item">{{ item }}</option>
          </select>
          <button class="workspace-action" :disabled="!search && !level && !source" @click="clearFilters">
            {{ t('control.clearFilters') }}
          </button>
        </div>
      </div>
    </section>
    <PageState :loading="loadingInitial && !logs.length" :error="loadError && !logs.length" :empty="!loadingInitial && !loadError && !logs.length" @retry="fetchInitialLogs" />
    <p v-if="logs.length && !filteredLogs.length" role="status" class="page-state">{{ t('control.noMatches') }}</p>

    <!-- ── Log list ──────────────────────────────────────────────── -->
    <div
      v-if="filteredLogs.length"
      ref="logsContainer"
      class="glass-panel rounded-[28px] p-3 sm:p-4 font-mono text-sm log-list overflow-y-auto"
    >
      <div
        v-for="(log, index) in filteredLogs"
        :key="index"
        class="log-row"
      >
        <span class="log-time">{{ formatDateTime(log.timestamp, locale) }}</span>
        <span :data-level="log.level" class="log-level">{{ log.level }}</span>
        <span class="log-source">{{ logSource(log) }}</span>
        <span class="log-msg">{{ log.message }}</span>
      </div>
    </div>
  </div>
</template>

<style scoped>
/* ── Header controls ─────────────────────────────────────────────── */
.logs-ctrl-btn {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 8px 14px;
  border-radius: 14px;
  border: 1px solid var(--border-subtle);
  background: var(--bg-panel-item);
  color: var(--text-secondary);
  font-size: 0.84rem;
  cursor: pointer;
  transition: background 0.15s, border-color 0.15s, color 0.15s;
}
.logs-ctrl-btn:hover {
  background: var(--bg-soft);
  color: var(--text-primary);
  border-color: var(--border-soft);
}
.logs-ctrl-btn--active {
  border-color: var(--accent-tint);
  color: var(--accent);
}


.logs-ctrl-btn { min-height: 44px; }
.logs-ctrl-btn--active { background: var(--accent-tint); border-color: var(--accent); }
.log-filters { display: grid; gap: .65rem; grid-template-columns: repeat(2, minmax(0, 1fr)); }
.log-filters > * { min-width: 0; width: 100%; }
.log-filters input, .log-filters button { grid-column: 1 / -1; }
.log-filters button:disabled { cursor: default; }
.log-list { height: max(18rem, 100dvh - 23rem); }
.log-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  gap: .35rem .8rem;
  align-items: baseline;
  padding: .65rem .35rem;
  border-bottom: 1px solid var(--border-subtle);
  overflow-wrap: anywhere;
}
.log-row:hover { background: var(--bg-panel-item); }
.log-time, .log-level, .log-source { color: var(--text-secondary); font-size: .78rem; }
.log-level { font-weight: 700; }
[data-level="ERROR"] { color: var(--danger); }
[data-level="WARN"] { color: var(--warning); }
[data-level="INFO"] { color: var(--success); }
.log-source, .log-msg { grid-column: 1 / -1; }
.log-source { color: var(--accent); }
.log-msg { color: var(--text-primary); white-space: pre-wrap; }

@media (min-width: 1000px) {
  .log-filters { grid-template-columns: 2fr 1fr 1.5fr auto; }
  .log-filters input, .log-filters button, .log-source, .log-msg { grid-column: auto; }
  .log-row { grid-template-columns: 11rem 3rem minmax(7rem, 18%) 1fr; }
}
</style>
