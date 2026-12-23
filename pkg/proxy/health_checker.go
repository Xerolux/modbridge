package proxy

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Debounce thresholds: a single failed dial must not flip the verdict (and
// fire callbacks) on a flapping target, and one successful dial after an
// outage must not declare recovery either — a rebooting controller accepts
// TCP long before its Modbus application answers.
const (
	defaultFailureThreshold = 3
	defaultSuccessThreshold = 2
)

type HealthChecker struct {
	mu          sync.RWMutex
	target      string
	interval    time.Duration
	timeout     time.Duration
	healthy     bool
	consecutive int
	successes   int
	// healthy flips only after this many consecutive failed/successful dials.
	failureThreshold int
	successThreshold int
	lastCheck        time.Time
	lastError        string
	ctx              context.Context
	cancel           context.CancelFunc
	wg               sync.WaitGroup
	log              func(string, string)
	onUnhealthy      func()
	onRecovery       func()
	running          bool
	paused           atomic.Bool // suspends checks while something else needs the target
	callbackMu       sync.Mutex  // prevents overlapping callbacks
}

type HealthStatus struct {
	Healthy          bool      `json:"healthy"`
	LastCheck        time.Time `json:"last_check"`
	LastError        string    `json:"last_error"`
	ConsecutiveFails int       `json:"consecutive_fails"`
	Interval         string    `json:"interval"`
}

func NewHealthChecker(target string, interval, timeout time.Duration, logFn func(string, string)) *HealthChecker {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}

	ctx, cancel := context.WithCancel(context.Background())

	hc := &HealthChecker{
		target:           target,
		interval:         interval,
		timeout:          timeout,
		healthy:          true,
		failureThreshold: defaultFailureThreshold,
		successThreshold: defaultSuccessThreshold,
		log:              logFn,
		ctx:              ctx,
		cancel:           cancel,
	}

	return hc
}

func (hc *HealthChecker) Start() {
	hc.mu.Lock()
	defer hc.mu.Unlock()

	if hc.running {
		return
	}
	hc.running = true

	select {
	case <-hc.ctx.Done():
		hc.ctx, hc.cancel = context.WithCancel(context.Background())
	default:
	}

	hc.wg.Add(1)
	go hc.loop()
}

// SetPaused suspends or resumes the periodic check. A paused checker keeps its
// last verdict and opens no connections, which matters for targets that serve
// only one Modbus session at a time.
func (hc *HealthChecker) SetPaused(paused bool) {
	hc.paused.Store(paused)
}

func (hc *HealthChecker) Stop() {
	hc.mu.Lock()
	if !hc.running {
		hc.mu.Unlock()
		return
	}
	hc.running = false
	hc.mu.Unlock()

	hc.cancel()
	hc.wg.Wait()
}

func (hc *HealthChecker) loop() {
	defer hc.wg.Done()

	ticker := time.NewTicker(hc.interval)
	defer ticker.Stop()

	for {
		select {
		case <-hc.ctx.Done():
			return
		case <-ticker.C:
			if hc.paused.Load() {
				continue
			}
			hc.check()
		}
	}
}

func (hc *HealthChecker) check() {
	ctx, cancel := context.WithTimeout(hc.ctx, hc.timeout)
	defer cancel()

	dialer := net.Dialer{Timeout: hc.timeout}
	conn, err := dialer.DialContext(ctx, "tcp", hc.target)

	hc.mu.Lock()
	defer hc.mu.Unlock()

	hc.lastCheck = time.Now()

	if err != nil {
		hc.successes = 0
		hc.consecutive++
		hc.lastError = err.Error()
		if hc.consecutive == 1 || hc.consecutive%5 == 0 {
			if hc.log != nil {
				hc.log("HC", "target unreachable: "+err.Error())
			}
		}
		if hc.healthy && hc.consecutive >= hc.failureThreshold {
			hc.healthy = false
			hc.successes = 0
			if hc.onUnhealthy != nil {
				hc.callbackMu.Lock()
				fn := hc.onUnhealthy
				hc.callbackMu.Unlock()
				if fn != nil {
					go fn()
				}
			}
		}
		return
	}

	conn.Close()

	if hc.healthy {
		hc.consecutive = 0
		hc.lastError = ""
		return
	}

	// Unhealthy: require sustained success before declaring recovery.
	hc.consecutive = 0
	hc.successes++
	if hc.successes < hc.successThreshold {
		return
	}

	hc.healthy = true
	hc.successes = 0
	hc.lastError = ""
	if hc.log != nil {
		hc.log("HC", "target is reachable again")
	}
	hc.callbackMu.Lock()
	fn := hc.onRecovery
	hc.callbackMu.Unlock()
	if fn != nil {
		go fn()
	}
}

func (hc *HealthChecker) IsHealthy() bool {
	hc.mu.RLock()
	defer hc.mu.RUnlock()
	return hc.healthy
}

func (hc *HealthChecker) SetOnUnhealthy(fn func()) {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	hc.onUnhealthy = fn
}

func (hc *HealthChecker) SetOnRecovery(fn func()) {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	hc.onRecovery = fn
}

func (hc *HealthChecker) GetStatus() HealthStatus {
	hc.mu.RLock()
	defer hc.mu.RUnlock()
	return HealthStatus{
		Healthy:          hc.healthy,
		LastCheck:        hc.lastCheck,
		LastError:        hc.lastError,
		ConsecutiveFails: hc.consecutive,
		Interval:         hc.interval.String(),
	}
}
