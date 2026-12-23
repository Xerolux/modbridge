import { ref, getCurrentScope, onScopeDispose } from 'vue';
import { appURL } from './appURL.js';
import { onUnauthorized } from './authEvents';
import { EVENT_SOURCE_CONFIG } from './constants';

export function useEventSource(url, options = {}) {
  const data = ref(null);
  const error = ref(null);
  const isConnected = ref(null); // null until the first open or error
  // Timestamp of the last received message; consumers use it (together with
  // isConnected) to detect stale connections and trigger a polling fallback.
  const lastMessageAt = ref(0);

  const eventSource = ref(null);
  let reconnectAttempts = 0;
  let reconnectTimeout = null;
  let livenessTimer = null;
  let listenersAttached = false;
  let unsubUnauthorized = null;
  let manualClose = false; // true when disconnect() is called explicitly
  let reconnecting = false;

  const handleOnline = () => {
    if (!manualClose && !document.hidden && navigator.onLine) {
      reconnectAttempts = 0;
      connect();
    }
  };

  const handleVisibilityChange = () => {
    if (
      !manualClose &&
      !document.hidden &&
      navigator.onLine &&
      (!isConnected.value || Date.now() - lastMessageAt.value > 45000)
    ) {
      reconnectAttempts = 0;
      connect();
    }
  };

  let attemptStarted = 0;
  const startMonitoring = () => {
    if (!livenessTimer) {
      livenessTimer = setInterval(() => {
        if (!manualClose && !document.hidden && eventSource.value && Date.now() - Math.max(attemptStarted, lastMessageAt.value) > 45000) {
          isConnected.value = false;
          connect();
        }
      }, 15000);
    }
    if (!listenersAttached) {
      window.addEventListener('online', handleOnline);
      document.addEventListener('visibilitychange', handleVisibilityChange);
      listenersAttached = true;
    }
    if (!unsubUnauthorized) {
      unsubUnauthorized = onUnauthorized(() => disconnect());
    }
  };

  const stopMonitoring = () => {
    if (livenessTimer) {
      clearInterval(livenessTimer);
      livenessTimer = null;
    }
    if (listenersAttached) {
      window.removeEventListener('online', handleOnline);
      document.removeEventListener('visibilitychange', handleVisibilityChange);
      listenersAttached = false;
    }
    if (unsubUnauthorized) {
      unsubUnauthorized();
      unsubUnauthorized = null;
    }
  };

  const connect = () => {
    attemptStarted = Date.now();
    manualClose = false;
    reconnecting = false;
    startMonitoring();

    if (reconnectTimeout) {
      clearTimeout(reconnectTimeout);
      reconnectTimeout = null;
    }

    if (eventSource.value) {
      eventSource.value.close();
      eventSource.value = null;
    }

    try {
      eventSource.value = new EventSource(appURL(url), {
        withCredentials: true,
        ...options,
      });

      eventSource.value.onopen = () => {
        isConnected.value = true;
        lastMessageAt.value = Date.now();
        error.value = null;
        reconnectAttempts = 0;
      };

      eventSource.value.addEventListener('heartbeat', () => {
        isConnected.value = true;
        lastMessageAt.value = Date.now();
      });

      eventSource.value.onmessage = (event) => {
        if (!isConnected.value) {
          isConnected.value = true;
        }
        lastMessageAt.value = Date.now();
        try {
          const parsed = JSON.parse(event.data);
          data.value = parsed;
        } catch {
          data.value = event.data;
        }
      };

      eventSource.value.onerror = () => {
        isConnected.value = false;

        // Don't reconnect if the user explicitly disconnected
        if (manualClose) return;
        if (reconnecting) return;

        // EventSource retries automatically unless it is closed. We own the
        // retry schedule below so only one connection attempt can be active.
        if (eventSource.value) {
          eventSource.value.close();
          eventSource.value = null;
        }

        // Exponential backoff with ±30% jitter, capped at MAX_DELAY — keeps
        // retrying indefinitely so long outages recover automatically.
        const base = Math.min(
          EVENT_SOURCE_CONFIG.INITIAL_DELAY * Math.pow(2, Math.min(reconnectAttempts, 10)),
          EVENT_SOURCE_CONFIG.MAX_DELAY
        );
        const jitter = (Math.random() * 0.6 - 0.3) * base;
        const backoffDelay = Math.max(100, base + jitter);
        reconnectAttempts++;
        reconnecting = true;

        reconnectTimeout = setTimeout(() => {
          connect();
        }, backoffDelay);
      };
    } catch (err) {
      error.value = err;
      isConnected.value = false;
    }
  };

  const disconnect = () => {
    stopMonitoring();
    manualClose = true;
    if (reconnectTimeout) {
      clearTimeout(reconnectTimeout);
      reconnectTimeout = null;
    }
    if (eventSource.value) {
      eventSource.value.close();
      eventSource.value = null;
    }
    isConnected.value = false;
    reconnectAttempts = 0;
    reconnecting = false;
  };

  connect();

  if (getCurrentScope()) {
    onScopeDispose(() => {
      disconnect();
    });
  }

  return {
    data,
    error,
    isConnected,
    lastMessageAt,
    disconnect,
    reconnect: connect,
  };
}
