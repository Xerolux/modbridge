// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package metrics

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Metrics tracks application metrics.
type Metrics struct {
	mu sync.RWMutex

	// Source for per-proxy counters that live outside this package.
	diagnostics        func() map[string]ProxyDiagnostics
	proxyStatsProvider func() map[string]ProxyStats

	// Counters (atomic)
	totalRequests    atomic.Int64
	totalErrors      atomic.Int64
	totalConnections atomic.Int64

	// Per-proxy metrics
	proxyMetrics map[string]*ProxyMetrics

	// System metrics
	startTime time.Time
}

// ProxyMetrics tracks metrics for a single proxy.
type ProxyMetrics struct {
	requests    atomic.Int64
	errors      atomic.Int64
	bytesIn     atomic.Int64
	bytesOut    atomic.Int64
	activeConns atomic.Int32

	// Latency tracking
	mu              sync.Mutex
	latencies       []time.Duration
	maxLatencyCount int
}

// NewMetrics creates a new metrics tracker.
func NewMetrics() *Metrics {
	return &Metrics{
		proxyMetrics: make(map[string]*ProxyMetrics),
		startTime:    time.Now(),
	}
}

// RegisterProxy registers a new proxy for metrics tracking.
func (m *Metrics) RegisterProxy(proxyID string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, exists := m.proxyMetrics[proxyID]; !exists {
		m.proxyMetrics[proxyID] = &ProxyMetrics{
			maxLatencyCount: 1000, // Keep last 1000 latencies
			latencies:       make([]time.Duration, 0, 1000),
		}
	}
}

// UnregisterProxy removes a proxy from metrics tracking.
func (m *Metrics) UnregisterProxy(proxyID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.proxyMetrics, proxyID)
}

// RecordRequest records a successful request.
func (m *Metrics) RecordRequest(proxyID string, latency time.Duration, bytesIn, bytesOut int64) {
	m.totalRequests.Add(1)

	m.mu.RLock()
	pm, exists := m.proxyMetrics[proxyID]
	m.mu.RUnlock()

	if exists {
		pm.requests.Add(1)
		pm.bytesIn.Add(bytesIn)
		pm.bytesOut.Add(bytesOut)
		pm.recordLatency(latency)
	}
}

// RecordError records an error.
func (m *Metrics) RecordError(proxyID string) {
	m.totalErrors.Add(1)

	m.mu.RLock()
	pm, exists := m.proxyMetrics[proxyID]
	m.mu.RUnlock()

	if exists {
		pm.errors.Add(1)
	}
}

// RecordConnection records a new connection.
func (m *Metrics) RecordConnection(proxyID string, active bool) {
	if active {
		m.totalConnections.Add(1)
	}

	m.mu.RLock()
	pm, exists := m.proxyMetrics[proxyID]
	m.mu.RUnlock()

	if exists {
		if active {
			pm.activeConns.Add(1)
		} else {
			pm.activeConns.Add(-1)
		}
	}
}

// recordLatency records a latency measurement.
func (pm *ProxyMetrics) recordLatency(latency time.Duration) {
	pm.mu.Lock()
	defer pm.mu.Unlock()

	if len(pm.latencies) >= pm.maxLatencyCount {
		// Remove oldest
		pm.latencies = pm.latencies[1:]
	}
	pm.latencies = append(pm.latencies, latency)
}

// GetStats returns current statistics.
func (m *Metrics) GetStats() Stats {
	m.mu.RLock()
	provider := m.proxyStatsProvider
	stats := Stats{
		TotalRequests:    m.totalRequests.Load(),
		TotalErrors:      m.totalErrors.Load(),
		TotalConnections: m.totalConnections.Load(),
		Uptime:           time.Since(m.startTime),
		ProxyStats:       make(map[string]ProxyStats, len(m.proxyMetrics)),
	}

	for proxyID, pm := range m.proxyMetrics {
		stats.ProxyStats[proxyID] = pm.getStats()
	}
	m.mu.RUnlock()

	if provider != nil {
		live := provider()
		var sumReqs, sumErrs, sumConns int64
		for id, ps := range live {
			stats.ProxyStats[id] = ps
			sumReqs += ps.Requests
			sumErrs += ps.Errors
			sumConns += int64(ps.ActiveConns)
		}
		if stats.TotalRequests == 0 {
			stats.TotalRequests = sumReqs
		}
		if stats.TotalErrors == 0 {
			stats.TotalErrors = sumErrs
		}
		if stats.TotalConnections == 0 {
			stats.TotalConnections = sumConns
		}
	}

	return stats
}

// getStats returns statistics for this proxy.
func (pm *ProxyMetrics) getStats() ProxyStats {
	pm.mu.Lock()
	defer pm.mu.Unlock()

	stats := ProxyStats{
		Requests:    pm.requests.Load(),
		Errors:      pm.errors.Load(),
		BytesIn:     pm.bytesIn.Load(),
		BytesOut:    pm.bytesOut.Load(),
		ActiveConns: int(pm.activeConns.Load()),
	}

	// Calculate latency percentiles
	if len(pm.latencies) > 0 {
		sorted := make([]time.Duration, len(pm.latencies))
		copy(sorted, pm.latencies)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })

		// Simple percentile calculation
		stats.LatencyP50 = sorted[len(sorted)*50/100]
		stats.LatencyP95 = sorted[len(sorted)*95/100]
		stats.LatencyP99 = sorted[len(sorted)*99/100]

		// Calculate average
		var sum time.Duration
		for _, l := range sorted {
			sum += l
		}
		stats.LatencyAvg = sum / time.Duration(len(sorted))
	}

	return stats
}

// Stats represents overall statistics.
type Stats struct {
	TotalRequests    int64
	TotalErrors      int64
	TotalConnections int64
	Uptime           time.Duration
	ProxyStats       map[string]ProxyStats
}

// ProxyStats represents statistics for a single proxy.
type ProxyStats struct {
	Requests    int64
	Errors      int64
	BytesIn     int64
	BytesOut    int64
	ActiveConns int
	LatencyAvg  time.Duration
	LatencyP50  time.Duration
	LatencyP95  time.Duration
	LatencyP99  time.Duration
}

// ProxyDiagnostics are per-proxy counters that live on the proxy itself rather
// than in this package: how often a late answer had to be discarded, and what
// the response cache and background poller are doing. They matter because they
// turn "it feels slow" into a number you can graph.
type ProxyDiagnostics struct {
	StaleResponses int64
	CacheHits      int64
	CacheMisses    int64
	CacheEntries   int
	PolledRequests int
}

// SetDiagnosticsProvider registers a source for those counters. Without one,
// the diagnostics are simply omitted from the output.
func (m *Metrics) SetDiagnosticsProvider(provider func() map[string]ProxyDiagnostics) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.diagnostics = provider
}

// SetProxyStatsProvider registers a source for live per-proxy stats.
func (m *Metrics) SetProxyStatsProvider(provider func() map[string]ProxyStats) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.proxyStatsProvider = provider
}

func (m *Metrics) currentDiagnostics() map[string]ProxyDiagnostics {
	m.mu.RLock()
	provider := m.diagnostics
	m.mu.RUnlock()
	if provider == nil {
		return nil
	}
	return provider()
}

// proxyMetricFamily describes one per-proxy Prometheus metric family.
type proxyMetricFamily struct {
	name string
	help string
	kind string
}

// proxyMetricFamilies lists the per-proxy families exported by
// GetPrometheusMetrics, so their HELP/TYPE lines can be written exactly once.
var proxyMetricFamilies = []proxyMetricFamily{
	{"modbridge_proxy_requests_total", "Total requests for proxy", "counter"},
	{"modbridge_proxy_errors_total", "Total errors for proxy", "counter"},
	{"modbridge_proxy_active_connections", "Active connections for proxy", "gauge"},
	{"modbridge_proxy_stale_responses_total", "Target responses discarded because they belonged to an abandoned request", "counter"},
	{"modbridge_proxy_cache_hits_total", "Reads answered from the response cache", "counter"},
	{"modbridge_proxy_cache_misses_total", "Reads that had to reach the target", "counter"},
	{"modbridge_proxy_cache_entries", "Registers currently held in the response cache", "gauge"},
	{"modbridge_proxy_polled_requests", "Requests the background poller keeps warm", "gauge"},
	{"modbridge_proxy_latency_seconds_avg", "Average latency for proxy", "gauge"},
	{"modbridge_proxy_latency_seconds_p50", "P50 latency for proxy", "gauge"},
	{"modbridge_proxy_latency_seconds_p95", "P95 latency for proxy", "gauge"},
	{"modbridge_proxy_latency_seconds_p99", "P99 latency for proxy", "gauge"},
	{"modbridge_proxy_bytes_in_total", "Total bytes received by proxy", "counter"},
	{"modbridge_proxy_bytes_out_total", "Total bytes sent by proxy", "counter"},
}

// GetPrometheusMetrics returns metrics in Prometheus format.
func (m *Metrics) GetPrometheusMetrics() string {
	stats := m.GetStats()

	var output strings.Builder

	// System-wide metrics
	output.WriteString("# HELP modbridge_total_requests Total number of requests\n")
	output.WriteString("# TYPE modbridge_total_requests counter\n")
	output.WriteString(fmt.Sprintf("modbridge_total_requests %d\n\n", stats.TotalRequests))

	output.WriteString("# HELP modbridge_total_errors Total number of errors\n")
	output.WriteString("# TYPE modbridge_total_errors counter\n")
	output.WriteString(fmt.Sprintf("modbridge_total_errors %d\n\n", stats.TotalErrors))

	output.WriteString("# HELP modbridge_total_connections Total number of connections\n")
	output.WriteString("# TYPE modbridge_total_connections counter\n")
	output.WriteString(fmt.Sprintf("modbridge_total_connections %d\n\n", stats.TotalConnections))

	output.WriteString("# HELP modbridge_uptime_seconds Uptime in seconds\n")
	output.WriteString("# TYPE modbridge_uptime_seconds gauge\n")
	output.WriteString(fmt.Sprintf("modbridge_uptime_seconds %f\n\n", stats.Uptime.Seconds()))

	diagnostics := m.currentDiagnostics()

	// Per-proxy metrics. HELP/TYPE lines must appear exactly once per metric
	// family — repeating them for every proxy makes Prometheus reject the scrape.
	for _, family := range proxyMetricFamilies {
		output.WriteString(fmt.Sprintf("# HELP %s %s\n", family.name, family.help))
		output.WriteString(fmt.Sprintf("# TYPE %s %s\n", family.name, family.kind))
	}

	for proxyID, proxyStats := range stats.ProxyStats {
		output.WriteString(fmt.Sprintf("modbridge_proxy_requests_total{proxy_id=%q} %d\n", proxyID, proxyStats.Requests))
		output.WriteString(fmt.Sprintf("modbridge_proxy_errors_total{proxy_id=%q} %d\n", proxyID, proxyStats.Errors))
		output.WriteString(fmt.Sprintf("modbridge_proxy_active_connections{proxy_id=%q} %d\n", proxyID, proxyStats.ActiveConns))

		if d, ok := diagnostics[proxyID]; ok {
			output.WriteString(fmt.Sprintf("modbridge_proxy_stale_responses_total{proxy_id=%q} %d\n", proxyID, d.StaleResponses))
			output.WriteString(fmt.Sprintf("modbridge_proxy_cache_hits_total{proxy_id=%q} %d\n", proxyID, d.CacheHits))
			output.WriteString(fmt.Sprintf("modbridge_proxy_cache_misses_total{proxy_id=%q} %d\n", proxyID, d.CacheMisses))
			output.WriteString(fmt.Sprintf("modbridge_proxy_cache_entries{proxy_id=%q} %d\n", proxyID, d.CacheEntries))
			output.WriteString(fmt.Sprintf("modbridge_proxy_polled_requests{proxy_id=%q} %d\n", proxyID, d.PolledRequests))
		}

		output.WriteString(fmt.Sprintf("modbridge_proxy_latency_seconds_avg{proxy_id=%q} %f\n", proxyID, proxyStats.LatencyAvg.Seconds()))
		output.WriteString(fmt.Sprintf("modbridge_proxy_latency_seconds_p50{proxy_id=%q} %f\n", proxyID, proxyStats.LatencyP50.Seconds()))
		output.WriteString(fmt.Sprintf("modbridge_proxy_latency_seconds_p95{proxy_id=%q} %f\n", proxyID, proxyStats.LatencyP95.Seconds()))
		output.WriteString(fmt.Sprintf("modbridge_proxy_latency_seconds_p99{proxy_id=%q} %f\n", proxyID, proxyStats.LatencyP99.Seconds()))
		output.WriteString(fmt.Sprintf("modbridge_proxy_bytes_in_total{proxy_id=%q} %d\n", proxyID, proxyStats.BytesIn))
		output.WriteString(fmt.Sprintf("modbridge_proxy_bytes_out_total{proxy_id=%q} %d\n", proxyID, proxyStats.BytesOut))
	}

	return output.String()
}
