// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"modbridge/pkg/config"
	"modbridge/pkg/database"
	"modbridge/pkg/logger"
	"modbridge/pkg/portmanager"
	"modbridge/pkg/rbac"
)

type auditLogResponse struct {
	*database.AuditLogEntry
	MACAddress string `json:"mac_address,omitempty"`
	DeviceName string `json:"device_name,omitempty"`
}

func normalizeIP(value string) string {
	ip := strings.TrimSpace(value)
	if ip == "" {
		return ""
	}

	if parsed := net.ParseIP(ip); parsed != nil {
		return parsed.String()
	}

	host, _, err := net.SplitHostPort(ip)
	if err == nil {
		host = strings.Trim(host, "[]")
		if parsed := net.ParseIP(host); parsed != nil {
			return parsed.String()
		}
		return host
	}

	return ip
}

func (s *Server) handleLogDownload(w http.ResponseWriter, r *http.Request) {
	if s.requirePermission(w, r, rbac.PermLogsExport) == nil {
		return
	}
	w.Header().Set("Content-Disposition", "attachment; filename=proxy.log")
	w.Header().Set("Content-Type", "application/json")
	logs := s.log.GetRecent(10000)
	if err := json.NewEncoder(w).Encode(logs); err != nil {
		s.log.Error("API", fmt.Sprintf("Failed to encode log download response: %v", err))
	}
}

func (s *Server) handleConfigExport(w http.ResponseWriter, r *http.Request) {
	if s.requirePermission(w, r, rbac.PermConfigExport) == nil {
		return
	}
	w.Header().Set("Content-Disposition", "attachment; filename=config.json")
	w.Header().Set("Content-Type", "application/json")

	cfg := s.cfgMgr.Get()
	cfg.AdminPassHash = ""
	cfg.EmailPassword = ""
	if err := json.NewEncoder(w).Encode(cfg); err != nil {
		s.log.Error("API", fmt.Sprintf("Failed to encode config export response: %v", err))
	}
}

// handleConfigRollback reverts the configuration to the state before the last
// change.  Only one level of undo is supported.
func (s *Server) handleConfigRollback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.requirePermission(w, r, rbac.PermConfigEdit) == nil {
		return
	}

	if !s.cfgMgr.CanRollback() {
		http.Error(w, "no previous configuration available for rollback", http.StatusConflict)
		return
	}

	if err := s.cfgMgr.Rollback(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Rebuild the running set from the restored configuration. StopAll +
	// Initialize would leave proxies the restored config no longer contains
	// running as ghosts; Reload replaces the whole set.
	if s.mgr != nil {
		if err := s.mgr.Reload(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]string{"status": "rolled back"}); err != nil {
		s.log.Error("API", fmt.Sprintf("Failed to encode rollback response: %v", err))
	}
}

func (s *Server) handleConfigImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	session := s.requirePermission(w, r, rbac.PermConfigImport)
	if session == nil {
		return
	}
	ip, ua := requestMeta(r)

	var newCfg config.Config
	if err := decodeJSON(w, r, &newCfg); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	currentCfg := s.cfgMgr.Get()
	newCfg.AdminPassHash = currentCfg.AdminPassHash
	newCfg.EmailPassword = currentCfg.EmailPassword

	v := config.NewValidator()
	if err := v.Validate(&newCfg); err != nil {
		if s.auditor != nil {
			s.auditor.LogConfigChange("config.imported", session.UserID, session.Username, err.Error(), ip, ua, false)
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := s.cfgMgr.Update(func(c *config.Config) error {
		*c = newCfg
		return nil
	}); err != nil {
		if s.auditor != nil {
			s.auditor.LogConfigChange("config.imported", session.UserID, session.Username, err.Error(), ip, ua, false)
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Replace the running set with the imported config. StopAll + Initialize
	// would leave proxies omitted from the import running as ghosts; Reload
	// drops them because it swaps the whole instance map.
	if s.mgr != nil {
		if err := s.mgr.Reload(); err != nil {
			if s.auditor != nil {
				s.auditor.LogConfigChange("config.imported", session.UserID, session.Username, err.Error(), ip, ua, false)
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if s.auditor != nil {
		s.auditor.LogConfigChange("config.imported", session.UserID, session.Username, "", ip, ua, true)
	}
	w.WriteHeader(http.StatusOK)
}

// validLogLevels is the allowlist of levels the running logger actually
// supports. Values outside it would fall into the logger's default case and
// silently raise the minimum level to ERROR, suppressing INFO and WARN.
var validLogLevels = map[string]logger.LogLevel{
	"DEBUG": logger.DEBUG,
	"INFO":  logger.INFO,
	"WARN":  logger.WARN,
	"ERROR": logger.ERROR,
}

// normalizeLogLevel trims and upper-cases a requested log level and returns
// the canonical LogLevel, or "" when the value is not in the allowlist.
func normalizeLogLevel(raw string) logger.LogLevel {
	level := validLogLevels[strings.ToUpper(strings.TrimSpace(raw))]
	return level
}

func (s *Server) handleSystemConfig(w http.ResponseWriter, r *http.Request) {
	permissionByMethod := map[string]rbac.Permission{
		http.MethodGet: rbac.PermConfigView,
		http.MethodPut: rbac.PermConfigEdit,
	}
	permission, exists := permissionByMethod[r.Method]
	if !exists {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	session := s.requirePermission(w, r, permission)
	if session == nil {
		return
	}
	ip, ua := requestMeta(r)

	if r.Method == http.MethodGet {
		cfg := s.cfgMgr.Get()
		// Sanitize sensitive fields before sending to client
		cfg.AdminPassHash = ""
		cfg.EmailPassword = ""
		w.Header().Set("Content-Type", "application/json")
		s.writeJSON(w, cfg)
		return
	}

	if r.Method == http.MethodPut {
		var req config.Config
		if err := decodeJSON(w, r, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		// Validate the log level before anything is persisted: an empty or
		// lowercase value must not reach SetLogLevel, where it would fall into
		// the default case of levelPriority and silence INFO/WARN.
		logLevel := normalizeLogLevel(req.LogLevel)
		if logLevel == "" {
			if s.auditor != nil {
				s.auditor.LogConfigChange("config.updated", session.UserID, session.Username,
					fmt.Sprintf("invalid log_level %q", req.LogLevel), ip, ua, false)
			}
			http.Error(w, fmt.Sprintf("invalid log_level %q: must be one of DEBUG, INFO, WARN, ERROR", req.LogLevel), http.StatusBadRequest)
			return
		}

		err := s.cfgMgr.Update(func(c *config.Config) error {
			c.LogLevel = string(logLevel)
			c.LogMaxSize = req.LogMaxSize
			c.LogMaxFiles = req.LogMaxFiles
			c.LogMaxAgeDays = req.LogMaxAgeDays
			c.TLSEnabled = req.TLSEnabled
			c.TLSCertFile = req.TLSCertFile
			c.TLSKeyFile = req.TLSKeyFile
			c.SessionTimeout = req.SessionTimeout
			c.CORSAllowedOrigins = req.CORSAllowedOrigins
			c.CORSAllowedMethods = req.CORSAllowedMethods
			c.CORSAllowedHeaders = req.CORSAllowedHeaders
			c.RateLimitEnabled = req.RateLimitEnabled
			c.RateLimitRequests = req.RateLimitRequests
			c.RateLimitBurst = req.RateLimitBurst
			c.IPWhitelistEnabled = req.IPWhitelistEnabled
			c.IPWhitelist = req.IPWhitelist
			c.IPBlacklistEnabled = req.IPBlacklistEnabled
			c.IPBlacklist = req.IPBlacklist
			c.EmailEnabled = req.EmailEnabled
			c.EmailSMTPServer = req.EmailSMTPServer
			c.EmailSMTPPort = req.EmailSMTPPort
			c.EmailFrom = req.EmailFrom
			c.EmailTo = req.EmailTo
			c.EmailUsername = req.EmailUsername
			// The GET handler sanitizes EmailPassword to "", so a normal
			// "save settings" round-trip sends an empty value back. Only
			// overwrite the stored secret when the client actually sends one.
			if req.EmailPassword != "" {
				c.EmailPassword = req.EmailPassword
			}
			c.EmailAlertOnError = req.EmailAlertOnError
			c.EmailAlertOnWarning = req.EmailAlertOnWarning
			c.BackupEnabled = req.BackupEnabled
			c.BackupInterval = req.BackupInterval
			c.BackupRetention = req.BackupRetention
			c.BackupPath = req.BackupPath
			c.BackupDatabase = req.BackupDatabase
			c.BackupConfig = req.BackupConfig
			c.MetricsEnabled = req.MetricsEnabled
			c.MetricsPort = req.MetricsPort
			c.DebugMode = req.DebugMode
			c.MaxConnections = req.MaxConnections
			return nil
		})

		if err != nil {
			status := http.StatusInternalServerError
			if strings.Contains(err.Error(), "refusing invalid configuration") {
				status = http.StatusBadRequest
			}
			http.Error(w, err.Error(), status)
			return
		}

		// Apply log level and rotation changes immediately to the running logger
		s.log.SetLogLevel(logLevel)
		s.log.SetRotation(logger.RotationConfig{
			MaxSizeMB:  req.LogMaxSize,
			MaxFiles:   req.LogMaxFiles,
			MaxAgeDays: req.LogMaxAgeDays,
		})

		if s.auditor != nil {
			s.auditor.LogConfigChange("config.updated", session.UserID, session.Username,
				fmt.Sprintf("log_level=%s", logLevel), ip, ua, true)
		}

		w.Header().Set("Content-Type", "application/json")
		s.writeJSON(w, map[string]string{"status": "ok"})
		return
	}
}

// startTime is fixed at process start so the reported uptime covers the whole
// run, not just the time since the first /api/system/info call. Assigning it at
// package initialisation also removes the unsynchronised lazy write.
var startTime = time.Now()

func (s *Server) handleSystemInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if s.requirePermission(w, r, rbac.PermSystemView) == nil {
		return
	}

	var memStats runtime.MemStats
	runtime.ReadMemStats(&memStats)

	proxies := s.mgr.GetProxies()
	runningProxies := 0

	for _, p := range proxies {
		if status, ok := p["status"].(string); ok && status == "Running" {
			runningProxies++
		}
	}

	info := map[string]interface{}{
		"uptime_seconds":  time.Since(startTime).Seconds(),
		"uptime_human":    time.Since(startTime).String(),
		"goroutines":      runtime.NumGoroutine(),
		"memory_alloc_mb": memStats.Alloc / 1024 / 1024,
		"memory_sys_mb":   memStats.Sys / 1024 / 1024,
		"memory_gc_mb":    memStats.NextGC / 1024 / 1024,
		"num_cpu":         runtime.NumCPU(),
		"total_proxies":   len(proxies),
		"running_proxies": runningProxies,
		"go_version":      runtime.Version(),
		"os":              runtime.GOOS,
		"arch":            runtime.GOARCH,
	}

	w.Header().Set("Content-Type", "application/json")
	s.writeJSON(w, info)
}

// handlePortDiagnostics checks port availability and shows process info
func (s *Server) handlePortDiagnostics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.requirePermission(w, r, rbac.PermSystemManage) == nil {
		return
	}

	var req struct {
		Ports []int `json:"ports"`
	}

	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONDecodeError(w, err)
		return
	}

	const maxDiagnosticPorts = 1000
	if len(req.Ports) > maxDiagnosticPorts {
		http.Error(w, fmt.Sprintf("too many ports (max %d)", maxDiagnosticPorts), http.StatusBadRequest)
		return
	}

	pm := portmanager.NewPortManager()
	results := pm.CheckPorts(req.Ports)

	w.Header().Set("Content-Type", "application/json")
	s.writeJSON(w, results)
}

// handlePortRelease forcefully releases a port
func (s *Server) handlePortRelease(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.requirePermission(w, r, rbac.PermSystemManage) == nil {
		return
	}

	var req struct {
		Port int `json:"port"`
		PID  int `json:"pid"`
	}

	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONDecodeError(w, err)
		return
	}

	pm := portmanager.NewPortManager()

	// Verify the port is actually in use before killing
	portInfo := pm.CheckPort(req.Port)
	if !portInfo.IsOpen {
		http.Error(w, "Port is already free", http.StatusConflict)
		return
	}

	// Security: the PID to kill must actually be the process listening on
	// req.Port. Without this check any authenticated user could kill arbitrary
	// system processes (sshd, the database, PID 1, ...) by supplying any PID.
	ownerPID := portInfo.ProcessPID
	if ownerPID <= 0 {
		http.Error(w, "Cannot determine the process owning this port", http.StatusBadRequest)
		return
	}
	if req.PID != ownerPID {
		http.Error(w, fmt.Sprintf("PID %d does not own port %d (owner is %d)", req.PID, req.Port, ownerPID), http.StatusBadRequest)
		return
	}

	// Kill the process
	if err := pm.KillProcess(req.PID); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	s.log.Warn("ADMIN", fmt.Sprintf("Process %d on port %d killed by user", req.PID, req.Port))

	w.Header().Set("Content-Type", "application/json")
	s.writeJSON(w, map[string]string{
		"status":  "ok",
		"message": "Process terminated successfully",
	})
}

// handleCheckProxyPorts checks all configured proxy ports
func (s *Server) handleCheckProxyPorts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if s.requirePermission(w, r, rbac.PermSystemView) == nil {
		return
	}

	cfg := s.cfgMgr.Get()
	var ports []int
	portMap := make(map[int]string) // port -> proxy name

	// Extract ports from config
	for _, proxy := range cfg.Proxies {
		// Parse port from listen_addr (format: ":502")
		portStr := proxy.ListenAddr
		if len(portStr) > 0 && portStr[0] == ':' {
			if port, err := strconv.Atoi(portStr[1:]); err == nil {
				ports = append(ports, port)
				portMap[port] = proxy.Name
			}
		}
	}

	// Check web port too
	webPortStr := cfg.WebPort
	if len(webPortStr) > 0 && webPortStr[0] == ':' {
		if port, err := strconv.Atoi(webPortStr[1:]); err == nil {
			ports = append(ports, port)
			portMap[port] = "WebUI"
		}
	}

	pm := portmanager.NewPortManager()
	results := pm.CheckPorts(ports)

	// Enrich results with proxy names
	for port, info := range results {
		if name, ok := portMap[port]; ok {
			info.State = "configured_for_" + name
		}
	}

	freeCount := countFreePortsInMap(results)

	w.Header().Set("Content-Type", "application/json")
	s.writeJSON(w, map[string]interface{}{
		"ports": results,
		"summary": map[string]int{
			"total":  len(ports),
			"free":   freeCount,
			"in_use": len(ports) - freeCount,
		},
	})
}

// countFreePortsInMap counts free ports in the results map
func countFreePortsInMap(results map[int]*portmanager.PortInfo) int {
	count := 0
	for _, info := range results {
		// IsOpen means a listener was found, i.e. the port is in use
		if !info.IsOpen {
			count++
		}
	}
	return count
}

// connectivityCheckBudget caps the total time the connectivity probe may take,
// no matter how many proxies are configured.
const connectivityCheckBudget = 5 * time.Second

// handleProxyConnectivityCheck checks if target devices are reachable
func (s *Server) handleProxyConnectivityCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.requirePermission(w, r, rbac.PermSystemView) == nil {
		return
	}

	cfg := s.cfgMgr.Get()
	proxies := cfg.Proxies
	if id := r.URL.Query().Get("proxy_id"); id != "" {
		proxies = nil
		for _, proxy := range cfg.Proxies {
			if proxy.ID == id {
				proxies = append(proxies, proxy)
				break
			}
		}
		if len(proxies) == 0 {
			http.Error(w, "Proxy not found", http.StatusNotFound)
			return
		}
	}
	results := make(map[string]map[string]interface{}, len(proxies))

	// Dial every target in parallel under one overall budget. Probing serially
	// with a 5s timeout each would exceed the server's WriteTimeout as soon as a
	// handful of targets are unreachable.
	ctx, cancel := context.WithTimeout(r.Context(), connectivityCheckBudget)
	defer cancel()

	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	dialer := &net.Dialer{}

	for _, proxy := range proxies {
		wg.Add(1)
		go func(proxy config.ProxyConfig) {
			defer wg.Done()

			testConn, err := dialer.DialContext(ctx, "tcp", proxy.TargetAddr)
			isReachable := err == nil
			var errorMsg string
			if err != nil {
				errorMsg = err.Error()
			}
			if testConn != nil {
				testConn.Close()
			}

			mu.Lock()
			results[proxy.ID] = map[string]interface{}{
				"name":        proxy.Name,
				"target":      proxy.TargetAddr,
				"reachable":   isReachable,
				"error":       errorMsg,
				"status":      "unknown",
				"listen_addr": proxy.ListenAddr,
			}
			mu.Unlock()
		}(proxy)
	}
	wg.Wait()

	w.Header().Set("Content-Type", "application/json")
	s.writeJSON(w, results)
}

func (s *Server) handleAuditLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if s.requirePermission(w, r, rbac.PermAuditView) == nil {
		return
	}

	if s.auditor == nil {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode([]interface{}{}); err != nil {
			s.log.Warn("API", fmt.Sprintf("failed to encode empty audit log response: %v", err))
		}
		return
	}

	limit := 50
	const maxAuditLimit = 1000
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
			if limit > maxAuditLimit {
				limit = maxAuditLimit
			}
		}
	}
	offset := 0
	if v := r.URL.Query().Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			offset = n
		}
	}

	logs, err := s.auditor.GetLogs(limit, offset)
	if err != nil {
		http.Error(w, "Failed to load audit logs", http.StatusInternalServerError)
		return
	}

	if logs == nil {
		logs = []*database.AuditLogEntry{}
	}

	deviceByIP := map[string]struct {
		mac  string
		name string
	}{}
	if s.mgr != nil {
		for _, device := range s.mgr.GetDevices() {
			normalized := normalizeIP(device.IP)
			if normalized == "" {
				continue
			}
			deviceByIP[normalized] = struct {
				mac  string
				name string
			}{mac: device.MAC, name: device.Name}
		}
	}

	response := make([]auditLogResponse, 0, len(logs))
	for _, entry := range logs {
		item := auditLogResponse{AuditLogEntry: entry}
		normalizedIP := normalizeIP(entry.IPAddress)
		if device, ok := deviceByIP[normalizedIP]; ok {
			if strings.TrimSpace(device.mac) != "" && strings.ToLower(device.mac) != "unknown" {
				item.MACAddress = device.mac
			}
			if strings.TrimSpace(device.name) != "" {
				item.DeviceName = device.name
			}
		}
		response = append(response, item)
	}

	w.Header().Set("Content-Type", "application/json")
	s.writeJSON(w, response)
}

func (s *Server) handleAuditLogsExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if s.requirePermission(w, r, rbac.PermAuditExport) == nil {
		return
	}

	if s.auditor == nil {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode([]interface{}{}); err != nil {
			s.log.Warn("API", fmt.Sprintf("failed to encode empty audit export response: %v", err))
		}
		return
	}

	data, err := s.auditor.ExportLogsJSON(10000)
	if err != nil {
		http.Error(w, "Failed to export audit logs", http.StatusInternalServerError)
		return
	}

	// Enrich export with MAC/device names when possible.
	var logs []*database.AuditLogEntry
	if err := json.Unmarshal([]byte(data), &logs); err == nil {
		deviceByIP := map[string]struct {
			mac  string
			name string
		}{}
		if s.mgr != nil {
			for _, device := range s.mgr.GetDevices() {
				normalized := normalizeIP(device.IP)
				if normalized == "" {
					continue
				}
				deviceByIP[normalized] = struct {
					mac  string
					name string
				}{mac: device.MAC, name: device.Name}
			}
		}

		enriched := make([]auditLogResponse, 0, len(logs))
		for _, entry := range logs {
			item := auditLogResponse{AuditLogEntry: entry}
			normalizedIP := normalizeIP(entry.IPAddress)
			if device, ok := deviceByIP[normalizedIP]; ok {
				if strings.TrimSpace(device.mac) != "" && strings.ToLower(device.mac) != "unknown" {
					item.MACAddress = device.mac
				}
				if strings.TrimSpace(device.name) != "" {
					item.DeviceName = device.name
				}
			}
			enriched = append(enriched, item)
		}

		if encoded, err := json.MarshalIndent(enriched, "", "  "); err == nil {
			data = string(encoded)
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", "attachment; filename=audit_logs.json")
	_, _ = w.Write([]byte(data))
}
