import { defineStore } from 'pinia';
import { ref, computed } from 'vue';
import axios, { fetchInitialProxyList } from '../axios.js';

export const THEMES = ['light', 'dark', 'bw'];
export const ACCENTS = ['sky', 'violet', 'emerald', 'amber', 'rose', 'mono'];

const readStoredTheme = () => {
  const stored = localStorage.getItem('modbridge_theme');
  if (stored === 'dark' || stored === 'light' || stored === 'bw') return stored;
  // Migrate legacy boolean key
  const legacy = localStorage.getItem('theme');
  if (legacy === 'dark') return 'dark';
  if (legacy === 'light') return 'light';
  // Default to the light theme (SLZB-style light UI). Users who prefer dark can
  // switch via the theme toggle; the choice is then persisted above.
  return 'light';
};

export const useAppStore = defineStore('app', () => {
  const proxies = ref([]);
  const webPort = ref('');
  const status = ref({
    setup_required: false,
    proxies: []
  });

  const isLoading = ref(false);
  const error = ref(null);

  // ── Theme system ────────────────────────────────────────────────
  // theme: 'light' | 'dark' | 'bw'  (bw = monochrome high-contrast)
  // accent: sky | violet | emerald | amber | rose | mono
  // density: 'comfortable' | 'compact'
  // reducedMotion: boolean — disables ambient animations for speed/battery
  const theme = ref(readStoredTheme());
  const accent = ref(localStorage.getItem('modbridge_accent') || 'mono');
  const density = ref(localStorage.getItem('modbridge_density') || 'comfortable');
  // An explicit stored choice wins; the OS preference only seeds the default.
  const storedReducedMotion = localStorage.getItem('modbridge_reduced_motion');
  const reducedMotion = ref(
    storedReducedMotion !== null
      ? storedReducedMotion === 'true'
      : window.matchMedia('(prefers-reduced-motion: reduce)').matches
  );

  // Backward-compatible boolean — true when in dark or bw mode (PrimeVue dark selector)
  const darkMode = computed(() => theme.value === 'dark' || theme.value === 'bw');

  const setTheme = (value) => {
    if (!THEMES.includes(value)) return;
    theme.value = value;
    localStorage.setItem('modbridge_theme', value);
    localStorage.removeItem('theme');
  };

  const setAccent = (value) => {
    if (!ACCENTS.includes(value)) return;
    accent.value = value;
    localStorage.setItem('modbridge_accent', value);
  };

  const setDensity = (value) => {
    if (value !== 'comfortable' && value !== 'compact') return;
    density.value = value;
    localStorage.setItem('modbridge_density', value);
  };

  const toggleReducedMotion = (value) => {
    reducedMotion.value = value !== undefined ? value : !reducedMotion.value;
    localStorage.setItem('modbridge_reduced_motion', String(reducedMotion.value));
  };

  // Legacy toggle kept for compatibility — cycles light/dark
  const toggleDarkMode = (value) => {
    if (value !== undefined) {
      setTheme(value ? 'dark' : 'light');
    } else {
      setTheme(theme.value === 'dark' ? 'light' : 'dark');
    }
  };

  // Re-applies the proxy order the user arranged in the config view.
  // Unknown proxies (new since last visit) keep server order at the end.
  const applyStoredProxyOrder = (list) => {
    let order = [];
    try {
      order = JSON.parse(localStorage.getItem('modbridge_proxy_order') || '[]');
    } catch {
      order = [];
    }
    if (!Array.isArray(order) || order.length === 0) return list;
    const rank = new Map(order.map((id, i) => [id, i]));
    return [...list].sort((a, b) => {
      const ra = rank.has(a.id) ? rank.get(a.id) : order.length;
      const rb = rank.has(b.id) ? rank.get(b.id) : order.length;
      return ra - rb;
    });
  };

  const fetchProxies = async ({ initial = false } = {}) => {
    try {
      isLoading.value = true;
      const res = await (initial ? fetchInitialProxyList() : axios.get('/api/proxies'));
      // Convert tags array to comma-separated string for editing
      proxies.value = applyStoredProxyOrder(res.data.map(proxy => ({
        ...proxy,
        tags: Array.isArray(proxy.tags) ? proxy.tags.join(', ') : proxy.tags || ''
      })));
      error.value = null;
    } catch (e) {
      error.value = e.response?.data || e.message;
    } finally {
      isLoading.value = false;
    }
  };

  // Write a freshly loaded proxy list into the store without a network round
  // trip. The Control and Dashboard views keep their own lists; mirroring them
  // here keeps e.g. the sidebar "running / total" counters current.
  const setProxies = (list) => {
    proxies.value = applyStoredProxyOrder((Array.isArray(list) ? list : []).map(proxy => ({
      ...proxy,
      tags: Array.isArray(proxy.tags) ? proxy.tags.join(', ') : proxy.tags || ''
    })));
  };

  // start_error from the last addProxy call: the backend creates the proxy
  // even when its auto-start fails and reports the reason on the 201 response.
  const lastStartError = ref('');
  const addProxy = async (proxyData) => {
    isLoading.value = true;
    lastStartError.value = '';
    try {
      const res = await axios.post('/api/proxies', proxyData);
      lastStartError.value = res.data?.start_error || '';
      // Full refetch needed to get the server-assigned ID and canonical state
      await fetchProxies();
      return true;
    } catch (e) {
      error.value = e.response?.data || e.message;
      return false;
    } finally {
      isLoading.value = false;
    }
  };

  const updateProxy = async (proxyData) => {
    isLoading.value = true;
    const index = proxies.value.findIndex(p => p.id === proxyData.id);
    const snapshot = index >= 0 ? { ...proxies.value[index] } : null;
    // Optimistic update — apply immediately, rollback on error
    if (index >= 0) {
      proxies.value[index] = { ...proxies.value[index], ...proxyData };
    }
    try {
      await axios.put('/api/proxies', proxyData);
      return true;
    } catch (e) {
      if (index >= 0 && snapshot) proxies.value[index] = snapshot;
      error.value = e.response?.data || e.message;
      return false;
    } finally {
      isLoading.value = false;
    }
  };

  const deleteProxy = async (id) => {
    isLoading.value = true;
    const index = proxies.value.findIndex(p => p.id === id);
    const snapshot = index >= 0 ? { ...proxies.value[index] } : null;
    // Optimistic removal — remove immediately, rollback on error
    if (index >= 0) proxies.value.splice(index, 1);
    try {
      await axios.delete(`/api/proxies?id=${id}`);
      return true;
    } catch (e) {
      if (index >= 0 && snapshot) proxies.value.splice(index, 0, snapshot);
      error.value = e.response?.data || e.message;
      return false;
    } finally {
      isLoading.value = false;
    }
  };

  const fetchWebPort = async () => {
    try {
      const res = await axios.get('/api/config/webport');
      webPort.value = res.data.web_port;
      error.value = null;
    } catch (e) {
      error.value = e.response?.data || e.message;
    }
  };

  const saveWebPort = async (port) => {
    isLoading.value = true;
    try {
      await axios.put('/api/config/webport', { web_port: port });
      webPort.value = port;
      return true;
    } catch (e) {
      error.value = e.response?.data || e.message;
      return false;
    } finally {
      isLoading.value = false;
    }
  };

  const fetchStatus = async () => {
    try {
      const res = await axios.get('/api/status');
      status.value = res.data;
      error.value = null;
    } catch (e) {
      error.value = e.response?.data || e.message;
    }
  };

  const restartSystem = async () => {
    try {
      await axios.post('/api/system/restart');
      return true;
    } catch (e) {
      error.value = e.response?.data || e.message;
      return false;
    }
  };

  const exportDeviceHistory = async (format = 'json', deviceIp = '') => {
    try {
      // The handler accepts device_ip alongside format; without device_ip it
      // exports the history of every device.
      const params = new URLSearchParams({ format });
      if (deviceIp) params.set('device_ip', deviceIp);
      const res = await axios.get(`/api/devices/history?${params}`, {
        responseType: 'blob'
      });
      const url = window.URL.createObjectURL(res.data);
      const a = document.createElement('a');
      a.href = url;
      a.download = `device_history.${format}`;
      document.body.appendChild(a);
      a.click();
      document.body.removeChild(a);
      window.URL.revokeObjectURL(url);
      return true;
    } catch (e) {
      error.value = e.response?.data || e.message;
      return false;
    }
  };

  return {
     proxies,
     webPort,
     status,
     isLoading,
     error,
     theme,
     accent,
     density,
     reducedMotion,
     darkMode,
     toggleDarkMode,
     setTheme,
     setAccent,
     setDensity,
     toggleReducedMotion,
     fetchProxies,
     setProxies,
     addProxy,
     lastStartError,
     updateProxy,
     deleteProxy,
     fetchWebPort,
     saveWebPort,
     fetchStatus,
     restartSystem,
     exportDeviceHistory
   };
});
