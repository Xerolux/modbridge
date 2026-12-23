<template>
  <div class="dashboard-container p-2 sm:p-4 flex flex-col gap-4 w-full overflow-x-hidden">
    <DataHealth :busy="refreshing" :failed="refreshFailed" :last-success="lastSuccess"
      :live="sseConnected" polling @refresh="fetchData(Boolean(error))" />
    <section class="glass-hero dashboard-hero p-4 sm:p-5">
      <div class="relative z-[1] grid gap-4">
        <h1 class="text-2xl font-bold text-[var(--text-primary)]">{{ t('dashboard.title') }}</h1>
        <ProxyStatusBar :proxies="proxies" />
      </div>
    </section>

    <div class="dashboard-header flex flex-wrap justify-between items-center gap-3">
      <div class="space-y-1">
        <h2 class="text-xl font-bold text-surface-900 dark:text-white">{{ t('dashboard.workspace') }}</h2>
      </div>

      <div class="dashboard-actions flex flex-wrap gap-2 sm:gap-3 w-full lg:w-auto">
        <Button
          v-if="errorProxyCount > 0 && auth.hasPermission('logs:view')"
          :label="t('dashboard.showErrors')"
          icon="pi pi-exclamation-triangle"
          severity="danger"
          outlined
          @click="goToLogs"
          class="w-full sm:w-auto"
        />
        <Button
          icon="pi pi-cog"
          @click="showConfigPanel = true"
          class="shrink-0"
          severity="secondary"
          :aria-label="t('dashboard.proxyConfigTooltip')"
          v-tooltip.bottom="t('dashboard.proxyConfigTooltip')"
        />
        <Button :label="t('dashboard.addWidget')" icon="pi pi-plus" @click="openAddWidget" class="grow sm:grow-0" />
        <Button :label="t('dashboard.resetLayout')" icon="pi pi-refresh" :disabled="loading || !!error" @click="resetLayout" severity="secondary" class="w-full sm:w-auto" />
      </div>
    </div>

    <div v-if="loading" class="glass-panel rounded-[28px] p-10 sm:p-12">
      <div class="relative z-[1] flex min-h-[360px] flex-col items-center justify-center text-center">
        <div class="loading-spinner">
          <i class="pi pi-spin pi-spinner text-5xl"></i>
        </div>
        <p class="mt-5 text-[var(--text-secondary)]">{{ t('dashboard.loadingHint') }}</p>
      </div>
    </div>

    <div v-else-if="error" class="glass-panel rounded-[28px] p-6 sm:p-8">
      <div class="relative z-[1] flex min-h-[360px] flex-col items-center justify-center text-center">
        <div class="mb-4 flex h-16 w-16 items-center justify-center rounded-2xl bg-red-500/15 text-red-300">
          <i class="pi pi-exclamation-triangle text-3xl"></i>
        </div>
        <h3 class="text-xl font-bold text-[var(--text-primary)]">{{ t('dashboard.loadErrorTitle') }}</h3>
        <p class="mt-2 max-w-lg text-sm text-[var(--text-muted)]">{{ errorMessage }}</p>
        <Button @click="fetchData(true)" :label="t('dashboard.retry')" class="mt-6" />
      </div>
    </div>

    <section v-show="!loading && !error" class="dashboard-stage glass-panel rounded-[28px] p-3 sm:p-4">
      <div class="relative z-[1]">
        <div class="mb-3 flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
          <div class="flex items-center gap-2 text-sm text-[var(--text-muted)]">
            <span class="status-dot" :class="isMobileLayout ? 'status-dot--unknown' : 'status-dot--running'"></span>
            <span>{{ isMobileLayout ? t('dashboard.mobileLayoutActive') : t('dashboard.dragDropActive') }}</span>
          </div>
          <div v-if="!isMobileLayout" class="text-xs text-[var(--text-muted)]">
            {{ layoutHint }}
          </div>
        </div>

        <div
          v-if="widgets.length === 0"
          class="empty-grid rounded-[24px] border border-dashed border-surface-300 dark:border-surface-600 p-10 text-center bg-surface-100/50 dark:bg-surface-800/50"
        >
          <div class="mx-auto mb-4 flex h-14 w-14 items-center justify-center rounded-2xl bg-surface-200 dark:bg-surface-700">
            <i class="pi pi-th-large text-2xl text-surface-400 dark:text-surface-500"></i>
          </div>
          <h3 class="mb-2 text-lg font-medium text-surface-700 dark:text-surface-200">{{ t('dashboard.noWidgets') }}</h3>
        </div>

        <div
          class="grid-stack-dashboard grid-stack min-h-[280px] sm:min-h-[520px] rounded-[24px] border border-gray-200 dark:border-white/10"
          :class="{ 'grid-stack-dashboard--editing': layoutEditing, 'hidden': widgets.length === 0 }"
        >
          <div v-if="layoutEditing" class="layout-edit-banner">
            <i class="pi pi-arrows-alt"></i>
            {{ t('dashboard.layoutEditBanner') }}
          </div>

          <Teleport v-for="widget in widgets" :key="widget.id" :to="'#mount_' + widget.id">
            <div class="relative h-full w-full p-2 sm:p-3 flex">
              <DashboardWidget
                :title="widget.title"
                :value="getWidgetValue(widget)"
                :status="getWidgetStatus(widget)"
                :active-connections="getWidgetConnections(widget)"
              />
              <button
                type="button"
                class="widget-remove"
                @click="removeWidget(widget.id)"
                :aria-label="$t('dashboard.widgetRemove')"
                :title="$t('dashboard.widgetRemove')"
              >
                <i class="pi pi-times text-sm"></i>
              </button>
            </div>
          </Teleport>
        </div>
      </div>
    </section>

    <Dialog v-model:visible="showAddWidget" :header="t('dashboard.addWidget')" :modal="true" class="w-11/12 sm:w-full max-w-[440px]">
      <div class="flex flex-col gap-4">
        <p class="text-sm text-[var(--text-muted)]">
          {{ t('dashboard.addWidgetHint') }}
        </p>
        <Dropdown
          v-model="selectedProxy"
          :options="availableProxyOptions"
          optionLabel="name"
          optionValue="id"
          :placeholder="t('dashboard.selectProxy')"
          filter
          class="w-full"
        />
        <Button :label="t('common.add')" @click="confirmAddWidget" :disabled="!selectedProxy" class="w-full" />
      </div>
    </Dialog>

    <ProxyConfigPanel
      :visible="showConfigPanel"
      :proxies="proxies"
      @close="showConfigPanel = false"
      @refresh="fetchData"
    />
  </div>
</template>

<script setup>
import ProxyStatusBar from '../components/ProxyStatusBar.vue';
import DataHealth from '../components/DataHealth.vue';
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue';
import { useConfirm } from 'primevue/useconfirm';
import { useAuthStore } from '../stores/auth';
import { useRouter } from 'vue-router';
import { useI18n } from "vue-i18n";
import { GridStack } from 'gridstack';
import 'gridstack/dist/gridstack.min.css';
import axios, { fetchInitialProxyList } from '../axios.js';
import Button from 'primevue/button';
import Dialog from 'primevue/dialog';
import Dropdown from 'primevue/select';
import DashboardWidget from '../components/DashboardWidget.vue';
import ProxyConfigPanel from '../components/ProxyConfigPanel.vue';
import { useEventSource } from '../utils/eventSource';
import { BREAKPOINTS, DASHBOARD_CONFIG, GRID_CONFIG } from '../utils/constants';
import { debounce, formatNumber } from '../utils/helpers';
import { useAppStore } from '../stores/appStore';

const STORAGE_KEY = 'dashboard_layout_v2';
const router = useRouter();
const auth = useAuthStore();
const confirm = useConfirm();
const { t } = useI18n();
const appStore = useAppStore();

const grid = ref(null);
const proxies = ref([]);
const widgets = ref([]);
const showAddWidget = ref(false);
const showConfigPanel = ref(false);
const selectedProxy = ref(null);
const loading = ref(true);
const refreshing = ref(false);
const refreshFailed = ref(false);
const lastSuccess = ref(null);
const error = ref(null);
const errorMessage = ref('');
const layoutEditing = ref(false);
const isMobileLayout = ref(window.innerWidth <= BREAKPOINTS.MOBILE);
const sseConnected = ref(null);
let sseDisconnect = null;
let sseWatchdogStop = null;
let unwatchData = null;
let unwatchConnected = null;
let gridInitialized = false;
let fetchVersion = 0;
let disposed = false;
// SSE update batching — coalesce rapid updates into a single rAF flush
let pendingSSEUpdates = new Map();
let sseBatchFrame = null;

// O(1) proxy lookup map — avoids O(n) find() calls inside per-widget render functions
const proxyMap = computed(() => new Map(proxies.value.map(p => [p.id, p])));
const errorProxyCount = computed(() => proxies.value.filter(proxy => proxy.status === 'Error').length);
const availableProxyOptions = computed(() => {
  const usedIds = new Set(widgets.value.map(widget => widget.proxy_id));
  return proxies.value
    .filter(proxy => !usedIds.has(proxy.id))
    .map(proxy => ({ name: proxy.name, id: proxy.id }));
});
const layoutHint = computed(() => {
  if (layoutEditing.value) return t('dashboard.layoutHintDropZone');
  return t('dashboard.layoutHintDrag');
});

const buildDefaultLayout = (proxyList) => proxyList.map((proxy, index) => ({
  x: (index % 3) * 2,
  y: Math.floor(index / 3) * 2,
  w: 2,
  h: 2,
  id: `w_default_${proxy.id}`,
  proxy_id: proxy.id,
  title: proxy.name,
  unit: 'req',
  status: proxy.status
}));

const getStoredLayout = () => {
  const raw = localStorage.getItem(STORAGE_KEY);
  if (!raw) return [];

  try {
    const parsed = JSON.parse(raw);
    return Array.isArray(parsed) ? parsed : [];
  } catch (parseError) {
    console.error(parseError);
    return [];
  }
};

const syncGridInteractivity = () => {
  if (!grid.value) return;

  if (isMobileLayout.value) {
    grid.value.enableMove(false);
    grid.value.enableResize(false);
    grid.value.setStatic(true);
  } else {
    grid.value.setStatic(false);
    grid.value.enableMove(true);
    grid.value.enableResize(true);
  }
};

const initializeGrid = () => {
  grid.value = GridStack.init({
    float: DASHBOARD_CONFIG.FLOATING,
    cellHeight: DASHBOARD_CONFIG.MIN_WIDGET_WIDTH,
    minRow: GRID_CONFIG.MIN_ROW,
    margin: GRID_CONFIG.MARGIN,
    column: 6,
    disableDrag: isMobileLayout.value,
    disableResize: isMobileLayout.value,
    columnOpts: {
      breakpoints: [
        { w: 640, c: 1 },
        { w: 768, c: 2 },
        { w: 1024, c: 3 },
        { w: 1280, c: 4 },
        { w: 1536, c: 6 }
      ]
    }
  }, '.grid-stack-dashboard');

  if (!grid.value) return;

  syncGridInteractivity();

  // Debounce intermediate change events (fires on every grid mutation during drag)
  const debouncedSaveLayout = debounce(saveLayout, 500);
  grid.value.on('change', () => {
    if (gridInitialized) debouncedSaveLayout();
  });
  grid.value.on('dragstart', () => {
    layoutEditing.value = true;
  });
  grid.value.on('dragstop', () => {
    layoutEditing.value = false;
    saveLayout();
  });
  grid.value.on('resizestart', () => {
    layoutEditing.value = true;
  });
  grid.value.on('resizestop', () => {
    layoutEditing.value = false;
    saveLayout();
  });

  const currentWidgets = [...widgets.value];
  widgets.value = [];
  currentWidgets.forEach(item => addWidgetToGrid(item));
  gridInitialized = true;
};

onMounted(async () => {
  try {
    await fetchData(true, true);
    if (disposed) return;

    // Initialize GridStack BEFORE loading widgets: the <Teleport> targets
    // (#mount_<id>) are created by GridStack.addWidget, so the grid must
    // exist before widgets.value is populated — otherwise Vue tries to
    // teleport into non-existent DOM nodes and crashes with
    // "Cannot read properties of null (reading 'emitsOptions')".
    await nextTick();
    initializeGrid();

    let layoutToLoad = getStoredLayout();
    if (!layoutToLoad.length) {
      layoutToLoad = buildDefaultLayout(proxies.value);
    }

    if (!error.value) loadGrid(layoutToLoad);
    window.addEventListener('resize', handleResize);

    const { data, disconnect, isConnected } = useEventSource('/api/proxies/stream');
    sseDisconnect = disconnect;

    unwatchConnected = watch(isConnected, val => { sseConnected.value = val; }, { immediate: true });

    // Lifecycle events arrive over SSE, request and client counts only via REST.
    const statsTimer = setInterval(() => {
      if (!error.value && !document.hidden && !disposed && !layoutEditing.value) fetchData();
    }, 15000);
    sseWatchdogStop = () => clearInterval(statsTimer);

    const flushSSEUpdates = () => {
      pendingSSEUpdates.forEach((proxyData) => updateProxyCollection(proxyData));
      pendingSSEUpdates.clear();
      sseBatchFrame = null;
    };

    unwatchData = watch(data, (eventData) => {
      if (!eventData) return;

      switch (eventData.type) {
        case 'proxy_added':
        case 'proxy_updated':
        case 'proxy_started':
        case 'proxy_stopped': {
          const proxyData = eventData.proxy;
          if (!proxyData) return;
          // Batch rapid SSE updates into a single rAF — prevents jank on high-frequency streams
          pendingSSEUpdates.set(proxyData.id, proxyData);
          if (!sseBatchFrame) sseBatchFrame = requestAnimationFrame(flushSSEUpdates);
          break;
        }
        case 'proxy_removed': {
          if (!eventData.proxy_id) return;
          pendingSSEUpdates.delete(eventData.proxy_id);
          // Remove the GridStack tile as well — filtering the widgets array
          // only unmounts the teleported content and would leave an empty cell.
          const widget = widgets.value.find(w => w.proxy_id === eventData.proxy_id);
          if (widget && grid.value) {
            const mount = document.getElementById(`mount_${widget.id}`);
            const gridItem = mount?.closest('.grid-stack-item');
            if (gridItem) grid.value.removeWidget(gridItem);
          }
          proxies.value = proxies.value.filter(proxy => proxy.id !== eventData.proxy_id);
          widgets.value = widgets.value.filter(w => w.proxy_id !== eventData.proxy_id);
          appStore.setProxies(proxies.value);
          saveLayout();
          break;
        }
      }
    });
  } catch (err) {
    error.value = true;
    errorMessage.value = err.message || t('dashboard.error');
    loading.value = false;
  }
});

const handleResize = debounce(() => {
  if (disposed) return;
  isMobileLayout.value = window.innerWidth <= BREAKPOINTS.MOBILE;
  syncGridInteractivity();
}, 150);

onUnmounted(() => {
  disposed = true;
  fetchVersion++;
  if (unwatchData) unwatchData();
  if (unwatchConnected) unwatchConnected();
  if (sseBatchFrame) cancelAnimationFrame(sseBatchFrame);
  if (sseWatchdogStop) sseWatchdogStop();
  window.removeEventListener('resize', handleResize);
  if (grid.value) {
    grid.value.destroy(false);
    grid.value = null;
  }
  if (sseDisconnect) {
    sseDisconnect();
  }
});

const updateProxyCollection = (proxyData) => {
  const index = proxies.value.findIndex(proxy => proxy.id === proxyData.id);
  if (index >= 0) {
    proxies.value[index] = proxyData;
  } else {
    proxies.value.push(proxyData);
  }

  const widgetIndex = widgets.value.findIndex(w => w.proxy_id === proxyData.id);
  if (widgetIndex >= 0) {
    widgets.value[widgetIndex].title = proxyData.name;
    widgets.value[widgetIndex].status = proxyData.status;
  }
  // SSE-driven changes also belong in the store (sidebar counters).
  appStore.setProxies(proxies.value);
};

const loadGrid = (layout) => {
  widgets.value = [];
  if (grid.value) {
    grid.value.removeAll();
  }
  const validLayout = layout.filter(item => {
    if (!item.proxy_id) return false;
    return proxies.value.some(p => p.id === item.proxy_id);
  });
  const nextWidgets = validLayout.map(item => {
    const id = item.id || `w_${item.proxy_id || Date.now()}`;
    const proxy = proxies.value.find(p => p.id === item.proxy_id);
    return {
      ...item,
      id,
      title: proxy ? proxy.name : item.title || t('common.error'),
      status: proxy ? proxy.status : item.status || 'Unknown'
    };
  });

  if (validLayout.length < layout.length) {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(validLayout));
  }

  if (grid.value) {
    nextWidgets.forEach(item => addWidgetToGrid(item));
  } else {
    widgets.value = nextWidgets;
  }
};

const addWidgetToGrid = (item) => {
  if (!grid.value) return;

  // Sanitize the id: it is interpolated into innerHTML below, so only allow
  // a safe character set (gridstack ids also break with spaces/quotes).
  const rawId = item.id || `w_${item.proxy_id || Date.now()}`;
  const id = String(rawId).replace(/[^A-Za-z0-9_-]/g, '_');
  const contentHtml = `<div id="mount_${id}" class="h-full w-full relative"></div>`;
  const el = grid.value.addWidget({
    x: item.x ?? 0,
    y: item.y ?? 0,
    w: item.w ?? 2,
    h: Math.max(item.h ?? 3, 3),
    minH: 3,
    id,
    content: ''
  });

  if (el) {
    const contentEl = el.querySelector('.grid-stack-item-content');
    if (contentEl) {
      contentEl.innerHTML = contentHtml;
    }
  }

  widgets.value.push({ ...item, id });
};

const saveLayout = () => {
  if (!grid.value) return;

  const items = grid.value.getGridItems();
  const layout = items
    .filter((item) => item.gridstackNode)
    .map((item) => {
      const widget = widgets.value.find(entry => entry.id === item.gridstackNode.id);
      return {
        x: item.gridstackNode.x,
        y: item.gridstackNode.y,
        w: item.gridstackNode.w,
        h: item.gridstackNode.h,
        id: item.gridstackNode.id,
        proxy_id: widget?.proxy_id || '',
        title: widget?.title || '',
        unit: widget?.unit || '',
        status: widget?.status || ''
      };
    });

  localStorage.setItem(STORAGE_KEY, JSON.stringify(layout));
};

const fetchData = async (isInitial = false, shareInitial = false) => {
  if (refreshing.value || disposed) return;
  refreshing.value = true;
  const thisVersion = ++fetchVersion;
  try {
    if (isInitial) loading.value = true;
    error.value = null;
    errorMessage.value = '';
    const res = await (shareInitial ? fetchInitialProxyList() : axios.get('/api/proxies'));
    if (disposed || thisVersion !== fetchVersion) return;
    proxies.value = res.data;
    // Mirror into the store so the sidebar counters stay current
    // (Layout.vue reads appStore.proxies).
    appStore.setProxies(proxies.value);
    refreshFailed.value = false;
    lastSuccess.value = new Date();
    if (isInitial) loading.value = false;
    await nextTick();
    if (disposed) return;
    if (grid.value && isInitial) {
      grid.value.onResize();
      if (!widgets.value.length && proxies.value.length) {
        const saved = getStoredLayout();
        loadGrid(saved.length ? saved : buildDefaultLayout(proxies.value));
      }
    }
  } catch (requestError) {
    if (disposed || thisVersion !== fetchVersion) return;
    const errorData = requestError.response?.data;
    refreshFailed.value = true;
    error.value = isInitial || !gridInitialized;
    errorMessage.value = typeof errorData === 'string' ? errorData : requestError.message || t('common.error');
    if (isInitial) loading.value = false;
    // No rethrow: fetchData is also used directly as a template event handler
    // (retry button, panel refresh), and the error state is already recorded.
  } finally {
    refreshing.value = false;
  }
};

const getWidgetValue = (widget) => {
  const proxy = proxyMap.value.get(widget.proxy_id);
  if (!proxy) return t('common.error');
  if (proxy.status === 'Running') {
    return `${formatNumber(proxy.requests || 0)} ${t("units.requests")}`;
  }
  return ['Error', 'Stopped'].includes(proxy.status) ? t('control.' + proxy.status.toLowerCase()) : proxy.status;
};

const getWidgetConnections = (widget) => {
  const proxy = proxyMap.value.get(widget.proxy_id);
  return proxy ? proxy.active_connections ?? 0 : null;
};

const getWidgetStatus = (widget) => {
  const proxy = proxyMap.value.get(widget.proxy_id);
  return proxy ? proxy.status : widget.status || t('common.error');
};

const openAddWidget = () => {
  selectedProxy.value = availableProxyOptions.value[0]?.id || null;
  showAddWidget.value = true;
};

const confirmAddWidget = () => {
  if (!selectedProxy.value) return;

  const existing = widgets.value.find(widget => widget.proxy_id === selectedProxy.value);
  if (existing) {
    showAddWidget.value = false;
    selectedProxy.value = null;
    return;
  }

  const proxy = proxies.value.find(entry => entry.id === selectedProxy.value);
  if (!proxy) return;

  addWidgetToGrid({
    x: 0,
    y: 0,
    w: 2,
    h: 2,
    proxy_id: selectedProxy.value,
    title: proxy.name,
    unit: 'req',
    status: proxy.status
  });

  showAddWidget.value = false;
  selectedProxy.value = null;
  nextTick(saveLayout);
};

const removeWidget = (id) => {
  const mount = document.getElementById(`mount_${id}`);
  if (mount) {
    const gridItem = mount.closest('.grid-stack-item');
    if (gridItem && grid.value) {
      grid.value.removeWidget(gridItem);
    }
  }

  widgets.value = widgets.value.filter(widget => widget.id !== id);
  saveLayout();
};

const resetLayout = () => confirm.require({
  header: t('dashboard.resetLayout'),
  message: t('dashboard.resetConfirm'),
  rejectLabel: t('common.cancel'),
  acceptLabel: t('dashboard.resetLayout'),
  accept: restoreDefaultLayout,
});

const restoreDefaultLayout = () => {
  localStorage.removeItem(STORAGE_KEY);
  loadGrid(buildDefaultLayout(proxies.value));
  saveLayout();
};

const goToLogs = () => {
  router.push({ path: '/logs', query: { level: 'ERROR' } });
};
</script>

<style scoped>
.dashboard-container {
  background: transparent;
  min-height: 100vh;
}

.dashboard-hero,
.dashboard-stage {
  position: relative;
  overflow: hidden;
}

.loading-spinner {
  position: relative;
  display: flex;
  height: 5.5rem;
  width: 5.5rem;
  align-items: center;
  justify-content: center;
  border-radius: 999px;
  background: var(--bg-panel-item);
}

.loading-spinner::before {
  content: '';
  position: absolute;
  inset: -6px;
  border-radius: 999px;
  border: 1px solid var(--accent-tint);
}

.grid-stack-dashboard {
  position: relative;
  padding: 0.35rem;
  background:
    linear-gradient(180deg, var(--bg-panel-item), var(--bg-dark-overlay));
}

.grid-stack-dashboard--editing {
  border-color: var(--accent);
}

.layout-edit-banner {
  position: absolute;
  top: 0.9rem;
  right: 0.9rem;
  z-index: 30;
  display: inline-flex;
  align-items: center;
  gap: 0.55rem;
  border-radius: 999px;
  border: 1px solid var(--border-subtle);
  background: var(--bg-surface-strong);
  padding: 0.45rem 0.8rem;
  font-size: 0.78rem;
  color: var(--text-secondary);
}

.widget-remove {
  position: absolute;
  top: 0.8rem;
  right: 0.8rem;
  z-index: 20;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 2.75rem;
  height: 2.75rem;
  border: 0;
  border-radius: 999px;
  background: var(--bg-surface-strong);
  color: var(--text-secondary);
  cursor: pointer;
  transition: background 0.2s ease, color 0.2s ease, transform 0.2s ease;
}

.widget-remove:hover {
  background: rgba(244, 63, 94, 0.22);
  color: #fecdd3;
  transform: scale(1.05);
}

.empty-grid {
  background: var(--bg-panel-item);
}

.grid-stack-item-content {
  height: 100%;
  border-radius: 24px;
  background: var(--bg-surface);
  border: 1px solid var(--border-soft);
  box-shadow: var(--shadow-soft);
  overflow: hidden;
  transition: transform 0.25s ease, box-shadow 0.25s ease, border-color 0.25s ease;
}

.grid-stack-item:hover .grid-stack-item-content {
  transform: translateY(-2px);
  border-color: var(--border-strong);
  box-shadow: var(--shadow-strong);
}

@media (max-width: 640px) {
  .grid-stack-item-content {
    border-radius: 18px;
  }

  .layout-edit-banner {
    left: 0.75rem;
    right: 0.75rem;
    justify-content: center;
  }
}
</style>
