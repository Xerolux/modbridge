<template>
  <div class="p-2 sm:p-4 flex flex-col gap-4 w-full">
    <DataHealth :failed="refreshError" :busy="isRefreshing" :last-success="lastRefreshed" @refresh="refreshNow" />
    <div class="flex flex-col sm:flex-row justify-between items-start sm:items-center gap-3 mb-2 sm:mb-4">
      <div class="flex items-center gap-3">
        <h1 class="text-xl sm:text-2xl font-bold text-gray-800 dark:text-gray-200">{{ t('audit.title') }}</h1>
        <div v-if="lastRefreshed" class="flex items-center gap-1.5 text-xs text-gray-400 dark:text-gray-500">
          <i class="pi pi-refresh text-[10px]" :class="{ 'pi-spin': isRefreshing }"></i>
          <span>{{ t('common.lastRefreshed') }}: {{ timeAgo }}</span>
        </div>
      </div>
      <div class="flex gap-2 w-full sm:w-auto">
        <Button
          v-if="auth.hasPermission('audit:export')"
          :label="t('audit.exportJson')"
          icon="pi pi-download"
          severity="success"
          @click="exportLogs"
          class="flex-1 sm:flex-none"
        />
        <Button
          :label="t('audit.refresh')"
          icon="pi pi-refresh"
          :loading="isRefreshing"
          @click="refreshNow"
          class="flex-1 sm:flex-none"
        />
      </div>
    </div>

    <SearchField v-model="search" />
    <PageState v-if="!hasLoaded" loading />
    <!-- The table stays mounted while a page loads and when a later page fails:
         DataTable only paginates by totalRecords in lazy mode and resets its
         page when re-created. -->
    <PageState v-else-if="error" error @retry="loadLogs" />
    <div v-if="hasLoaded && (!error || auditLogs.length)" class="glass-card rounded-3xl border border-gray-200 dark:border-white/10 overflow-hidden">
      <DataTable
        lazy
        :first="offset"
        :loading="loading"
        :value="filteredEntries"
        :paginator="true"
        :rows="limit"
        :rowsPerPageOptions="[25, 50, 100]"
        :totalRecords="totalRecords"
        @page="onPage"
        @sort="onSort"
        stripedRows
        responsiveLayout="scroll"
        class="p-datatable-sm"
        :globalFilterFields="['action', 'username', 'resource_type', 'ip_address', 'mac_address', 'device_name']"
      >
        <Column field="timestamp" :header="t('audit.colTimestamp')" sortable>
          <template #body="{ data }">
             <span class="text-gray-600 dark:text-gray-300 text-sm">{{ formatTimestamp(data.timestamp) }}</span>
          </template>
        </Column>
        <Column field="username" :header="t('audit.colUser')" sortable>
          <template #body="{ data }">
            <div class="flex items-center gap-2">
               <i class="pi pi-user text-gray-400 text-sm"></i>
               <span class="text-gray-800 dark:text-gray-200">{{ data.username || data.user_id || t('audit.system') }}</span>
            </div>
          </template>
        </Column>
        <Column field="action" :header="t('audit.colAction')" sortable>
          <template #body="{ data }">
            <Tag :value="data.action" :severity="getActionSeverity(data.action)" />
          </template>
        </Column>
        <Column field="resource" :header="t('audit.colResource')">
          <template #body="{ data }">
             <span class="text-gray-600 dark:text-gray-300">
              {{ data.resource_type }}{{ data.resource_id ? ':' + data.resource_id : '' }}
            </span>
          </template>
        </Column>
        <Column field="ip_address" :header="t('audit.colIp')">
          <template #body="{ data }">
             <span class="text-gray-500 dark:text-gray-400 text-sm" :title="data.ip_address || '-'">
              {{ data.ip_address || '-' }}
            </span>
          </template>
        </Column>
        <Column field="mac_address" :header="t('audit.colMac')">
          <template #body="{ data }">
            <div class="flex flex-col">
               <span class="text-gray-500 dark:text-gray-300 text-sm" :title="data.mac_address || '-'">
                 {{ data.mac_address || '-' }}
               </span>
               <span v-if="data.device_name" class="text-gray-400 dark:text-gray-500 text-xs" :title="data.device_name">
                {{ data.device_name }}
              </span>
            </div>
          </template>
        </Column>
        <Column field="success" :header="t('audit.colStatus')" sortable>
          <template #body="{ data }">
            <Tag
              :value="data.success ? t('audit.statusSuccess') : t('audit.statusFailed')"
              :severity="data.success ? 'success' : 'danger'"
            />
          </template>
        </Column>
        <Column field="details" :header="t('audit.colDetails')">
          <template #body="{ data }">
             <span class="text-gray-500 dark:text-gray-400 text-sm truncate block max-w-[200px]" :title="data.details">
              {{ data.details || '-' }}
            </span>
          </template>
        </Column>
        <template #empty><PageState empty /></template>
      </DataTable>
    </div>
  </div>
</template>

<script setup>
import SearchField from '../../components/SearchField.vue';
import PageState from '../../components/PageState.vue';
import DataHealth from '../../components/DataHealth.vue';
import { computed, ref, watch, onMounted, onUnmounted } from 'vue';
import { useI18n } from 'vue-i18n';
import axios from '../../axios.js';
import DataTable from 'primevue/datatable';
import Column from 'primevue/column';
import Button from 'primevue/button';
import Tag from 'primevue/tag';
import { useToast } from 'primevue/usetoast';
import { useAuthStore } from '../../stores/auth';
import { useAutoRefresh } from '../../utils/useAutoRefresh';
import { REFRESH_INTERVALS } from '../../utils/constants';

const { t, locale } = useI18n();
const auth = useAuthStore();

const auditLogs = ref([]);
const search = ref('');
// Sorting applies to the loaded page: the table is lazy, so DataTable only
// emits the sort event instead of ordering the rows itself.
const sortField = ref(null);
const sortOrder = ref(0);
const onSort = (event) => {
  sortField.value = event.sortField;
  sortOrder.value = event.sortOrder;
};
const compareEntries = (a, b) => {
  if (!sortField.value || !sortOrder.value) return 0;
  const x = a[sortField.value];
  const y = b[sortField.value];
  let result;
  if (typeof x === 'boolean' || typeof y === 'boolean') {
    result = Number(Boolean(x)) - Number(Boolean(y));
  } else {
    result = String(x ?? '').localeCompare(String(y ?? ''));
  }
  return result * sortOrder.value;
};
const filteredEntries = computed(() => {
  const term = search.value.toLowerCase();
  return auditLogs.value
    .filter(entry => Object.values(entry).some(value => String(value ?? '').toLowerCase().includes(term)))
    .sort(compareEntries);
});
const loading = ref(true);
// Switches from the initial loading state to the table, which then stays
// mounted for every following page request.
const hasLoaded = ref(false);
const error = ref(null);
const limit = ref(50);
const offset = ref(0);
const totalRecords = ref(0);
const toast = useToast();

// Server-side paging: the API supports offset and limit (≤1000) but returns no
// total count. A full page means another page may follow, so advertise one
// extra row; a short page ends the set.
// Page changes and the auto-refresh can overlap and answer out of order, so
// only the newest request may update the table.
let requestSeq = 0;

const fetchPage = async ({ signal } = {}) => {
  const seq = ++requestSeq;
  try {
    const response = await axios.get(`/api/audit/logs?limit=${limit.value}&offset=${offset.value}`, { signal });
    if (seq !== requestSeq) return false;
    const rows = response.data || [];
    // Entries were deleted since this page was shown: step back to the last
    // page that still has rows instead of presenting an empty page.
    if (!rows.length && offset.value > 0) {
      offset.value = Math.max(0, offset.value - limit.value);
      return fetchPage({ signal });
    }
    auditLogs.value = rows;
    totalRecords.value = offset.value + (rows.length === limit.value ? rows.length + 1 : rows.length);
    return true;
  } catch (e) {
    if (!signal && seq === requestSeq) {
      error.value = e.response?.data || t('audit.loadFailed');
      console.error('Failed to load audit logs:', e);
    }
    return false;
  }
};

const onPage = (event) => {
  limit.value = event.rows;
  offset.value = event.first;
  loadLogs();
};

const loadLogs = async () => {
  loading.value = true;
  error.value = null;
  await fetchPage();
  hasLoaded.value = true;
  loading.value = false;
};

// The search filters the loaded page, so it always starts at the first page.
watch(search, () => {
  if (offset.value !== 0) {
    offset.value = 0;
    loadLogs();
  }
});

const exportLogs = async () => {
  try {
    const response = await axios.get('/api/audit/logs/export');
    const blob = new Blob([JSON.stringify(response.data, null, 2)], { type: 'application/json' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = `audit_logs_${new Date().toISOString().split('T')[0]}.json`;
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    URL.revokeObjectURL(url);
    toast.add({ severity: 'success', summary: t('common.success'), detail: t('audit.exported'), life: 3000 });
  } catch (e) {
    toast.add({ severity: 'error', summary: t('common.error'), detail: t('audit.exportError'), life: 5000 });
  }
};

const formatTimestamp = (ts) => {
  if (!ts) return '-';
  return new Date(ts).toLocaleString(locale.value, {
    day: '2-digit',
    month: '2-digit',
    year: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit'
  });
};

const getActionSeverity = (action) => {
  if (!action) return 'secondary';
  const actionLower = action.toLowerCase();
  if (actionLower.includes('delete') || actionLower.includes('remove')) return 'danger';
  if (actionLower.includes('create') || actionLower.includes('add')) return 'success';
  if (actionLower.includes('update') || actionLower.includes('edit')) return 'info';
  if (actionLower.includes('login') || actionLower.includes('logout')) return 'warn';
  return 'secondary';
};

const silentFetchLogs = async ({ signal } = {}) => {
  const ok = await fetchPage({ signal });
  if (ok) error.value = null;
  return ok;
};

const { lastRefreshed, isRefreshing, refreshError, refreshNow } = useAutoRefresh(silentFetchLogs, REFRESH_INTERVALS.AUDIT);

const timeAgo = ref('');
let timeAgoTimer = null;

const updateTimeAgo = () => {
  if (!lastRefreshed.value) { timeAgo.value = ''; return; }
  const diff = Math.floor((Date.now() - lastRefreshed.value.getTime()) / 1000);
  if (diff < 5) { timeAgo.value = t('common.justNow'); return; }
  if (diff < 60) { timeAgo.value = t('common.secondsAgo', { n: diff }); return; }
  if (diff < 120) { timeAgo.value = t('common.minuteAgo'); return; }
  timeAgo.value = t('common.minutesAgo', { n: Math.floor(diff / 60) });
};

onMounted(() => {
  loadLogs();
  timeAgoTimer = setInterval(updateTimeAgo, 5000);
});

onUnmounted(() => {
  if (timeAgoTimer) clearInterval(timeAgoTimer);
});
</script>
