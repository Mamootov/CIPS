package pipeline

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"cips/internal/domain"
)

// OrchestratorCallbacks defines real-time event hooks for dashboard/CLI updates.
type OrchestratorCallbacks struct {
	OnStatsUpdate func(stats domain.ScanSessionStats)
	OnItemUpdate  func(report *domain.ProxyEvaluationReport)
}

type ipResultProbe interface {
	EvaluateWithIP(ctx context.Context, endpoint string) (domain.ProbeResult, *domain.IPEnrichment)
}

type legacyIPEnricher interface {
	ExtractIPInfo(ctx context.Context, endpoint string) (domain.IPEnrichment, error)
}

type runConfig struct {
	probes          []domain.IProbe
	speedProbe      domain.IProbe
	enableSpeedtest bool
	callbacks       OrchestratorCallbacks
	concurrency     int
	pingTimeout     int
	probeTimeout    int
}

// Orchestrator manages the end-to-end two-stage proxy scanning pipeline.
type Orchestrator struct {
	mu              sync.RWMutex
	engine          domain.IProxyEngine
	probes          []domain.IProbe
	speedProbe      domain.IProbe
	enableSpeedtest bool
	callbacks       OrchestratorCallbacks
	concurrency     int
	pingTimeout     int
	probeTimeout    int
	cancelFunc      context.CancelFunc
	isRunning       atomic.Bool
}

// NewOrchestrator constructs a configured pipeline orchestrator.
func NewOrchestrator(
	engine domain.IProxyEngine,
	probes []domain.IProbe,
	concurrency int,
	pingTimeout int,
	probeTimeout int,
	callbacks OrchestratorCallbacks,
) *Orchestrator {
	if concurrency <= 0 {
		concurrency = 20
	}
	if pingTimeout <= 0 {
		pingTimeout = 3000
	}
	if probeTimeout <= 0 {
		probeTimeout = 8000
	}

	return &Orchestrator{
		engine:       engine,
		probes:       probes,
		callbacks:    callbacks,
		concurrency:  concurrency,
		pingTimeout:  pingTimeout,
		probeTimeout: probeTimeout,
	}
}

// SetCallbacks wires real-time event hooks safely without reconstructing the orchestrator.
func (o *Orchestrator) SetCallbacks(callbacks OrchestratorCallbacks) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.callbacks = callbacks
}

// SetSpeedOptions configures conditional download speed measurement.
func (o *Orchestrator) SetSpeedOptions(enable bool, probe domain.IProbe) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.enableSpeedtest = enable
	o.speedProbe = probe
}

// SetProbes dynamically updates active probes.
func (o *Orchestrator) SetProbes(probes []domain.IProbe) {
	o.mu.Lock()
	defer o.mu.Unlock()
	copied := make([]domain.IProbe, len(probes))
	copy(copied, probes)
	o.probes = copied
}

// SetConcurrency dynamically updates the worker concurrency.
func (o *Orchestrator) SetConcurrency(c int) {
	if c > 0 {
		o.mu.Lock()
		o.concurrency = c
		o.mu.Unlock()
	}
}

// SetTimeouts updates Stage 1 ping and Stage 2 probe timeouts.
func (o *Orchestrator) SetTimeouts(p1Timeout, p2Timeout int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if p1Timeout > 0 {
		o.pingTimeout = p1Timeout
	}
	if p2Timeout > 0 {
		o.probeTimeout = p2Timeout
	}
}

// Cancel terminates any currently executing scan session immediately.
func (o *Orchestrator) Cancel() {
	o.mu.Lock()
	cancel := o.cancelFunc
	o.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	o.isRunning.Store(false)
	_ = o.engine.Shutdown()
}

// IsRunning indicates if a scan is currently active.
func (o *Orchestrator) IsRunning() bool {
	return o.isRunning.Load()
}

func (o *Orchestrator) snapshotRunConfig() runConfig {
	o.mu.RLock()
	defer o.mu.RUnlock()

	probesCopy := make([]domain.IProbe, len(o.probes))
	copy(probesCopy, o.probes)

	return runConfig{
		probes:          probesCopy,
		speedProbe:      o.speedProbe,
		enableSpeedtest: o.enableSpeedtest,
		callbacks:       o.callbacks,
		concurrency:     o.concurrency,
		pingTimeout:     o.pingTimeout,
		probeTimeout:    o.probeTimeout,
	}
}

func snapshotStats(stats *domain.ScanSessionStats, running bool) domain.ScanSessionStats {
	return domain.ScanSessionStats{
		SessionID:     stats.SessionID,
		StartTime:     stats.StartTime,
		TotalIngested: stats.TotalIngested,
		Deduplicated:  stats.Deduplicated,
		Stage1Alive:   atomic.LoadInt64(&stats.Stage1Alive),
		Stage1Dead:    atomic.LoadInt64(&stats.Stage1Dead),
		Stage2Clean:   atomic.LoadInt64(&stats.Stage2Clean),
		Stage2Failed:  atomic.LoadInt64(&stats.Stage2Failed),
		IsRunning:     running,
	}
}

// Execute runs the two-stage evaluation pipeline across the provided proxy candidates.
func (o *Orchestrator) Execute(parentCtx context.Context, candidates []domain.ProxyConfig) ([]*domain.ProxyEvaluationReport, error) {
	if len(candidates) == 0 {
		return nil, nil
	}

	if !o.isRunning.CompareAndSwap(false, true) {
		return nil, fmt.Errorf("a scan is already in progress")
	}

	cfg := o.snapshotRunConfig()

	ctx, cancel := context.WithCancel(parentCtx)
	o.mu.Lock()
	o.cancelFunc = cancel
	o.mu.Unlock()
	defer func() {
		cancel()
		o.mu.Lock()
		o.cancelFunc = nil
		o.mu.Unlock()
	}()

	stats := domain.ScanSessionStats{
		SessionID:     fmt.Sprintf("session-%d", time.Now().Unix()),
		StartTime:     time.Now().Unix(),
		TotalIngested: len(candidates),
		Deduplicated:  len(candidates),
		IsRunning:     true,
	}

	defer func() {
		o.isRunning.Store(false)
		if cfg.callbacks.OnStatsUpdate != nil {
			cfg.callbacks.OnStatsUpdate(snapshotStats(&stats, false))
		}
	}()

	if cfg.callbacks.OnStatsUpdate != nil {
		cfg.callbacks.OnStatsUpdate(snapshotStats(&stats, true))
	}

	reports := make([]*domain.ProxyEvaluationReport, len(candidates))
	for i, c := range candidates {
		reports[i] = domain.NewReport(c)
		if cfg.callbacks.OnItemUpdate != nil {
			cfg.callbacks.OnItemUpdate(reports[i].Clone())
		}
	}

	// -------------------------------------------------------------
	// STAGE 1: Fast Reachability Handshake (Ping Triage)
	// -------------------------------------------------------------
	stage1Pool := NewWorkerPool(ctx, cfg.concurrency*2) // Fast pings can use higher concurrency
	var aliveReports []*domain.ProxyEvaluationReport
	var aliveMu sync.Mutex

	for _, rep := range reports {
		r := rep
		r.State = domain.StateStage1Testing
		if cfg.callbacks.OnItemUpdate != nil {
			cfg.callbacks.OnItemUpdate(r.Clone())
		}

		stage1Pool.Submit(func() {
			latency, err := FastPing(ctx, r.Config, cfg.pingTimeout)
			if err != nil {
				r.Stage1Passed = false
				r.Stage1LatencyMs = 0
				r.State = domain.StateStage1Dead
				r.IsClean = false
				for _, p := range cfg.probes {
					r.ProbeResults[p.ID()] = domain.ProbeResult{
						ProbeID:      p.ID(),
						ProbeName:    p.Name(),
						Status:       domain.StatusFail,
						ErrorMessage: fmt.Sprintf("Ping handshake failed: %v", err),
						Diagnostic: &domain.DiagnosticInfo{
							Layer:            domain.LayerUpstreamProxy,
							InterceptionType: domain.InterceptUpstreamRefused,
							Summary:          "TCP/TLS handshake failed during Stage 1 triage",
						},
					}
				}
				atomic.AddInt64(&stats.Stage1Dead, 1)
			} else {
				r.Stage1Passed = true
				r.Stage1LatencyMs = latency
				r.State = domain.StateStage2Testing
				atomic.AddInt64(&stats.Stage1Alive, 1)

				aliveMu.Lock()
				aliveReports = append(aliveReports, r)
				aliveMu.Unlock()
			}

			if cfg.callbacks.OnItemUpdate != nil {
				cfg.callbacks.OnItemUpdate(r.Clone())
			}
			if cfg.callbacks.OnStatsUpdate != nil {
				cfg.callbacks.OnStatsUpdate(snapshotStats(&stats, true))
			}
		})
	}

	stage1Pool.Wait()

	if ctx.Err() != nil {
		return reports, ctx.Err()
	}

	// -------------------------------------------------------------
	// STAGE 2: Service Probing & IP Metadata Enrichment
	// -------------------------------------------------------------
	if len(aliveReports) > 0 && len(cfg.probes) > 0 {
		batchSize := cfg.concurrency
		if batchSize <= 0 {
			batchSize = 20
		}

		for start := 0; start < len(aliveReports); start += batchSize {
			if ctx.Err() != nil {
				break
			}

			end := start + batchSize
			if end > len(aliveReports) {
				end = len(aliveReports)
			}

			chunkReports := aliveReports[start:end]
			chunkConfigs := make([]domain.ProxyConfig, len(chunkReports))
			for i, r := range chunkReports {
				chunkConfigs[i] = r.Config
			}

			// Launch pool of local proxy tunnels
			instances, err := o.engine.StartPool(ctx, chunkConfigs)
			if err != nil {
				// Bounded fallback: isolate individual configs without spawning an unbounded storm of Xray processes
				fbConcurrency := 4
				if len(chunkReports) < fbConcurrency {
					fbConcurrency = len(chunkReports)
				}
				fbPool := NewWorkerPool(ctx, fbConcurrency)

				for _, r := range chunkReports {
					rep := r
					fbPool.Submit(func() {
						singleInstance, sErr := o.engine.StartPool(ctx, []domain.ProxyConfig{rep.Config})
						if sErr != nil || len(singleInstance) == 0 {
							rep.State = domain.StateComplete
							rep.IsClean = false
							for _, p := range cfg.probes {
								rep.ProbeResults[p.ID()] = domain.ProbeResult{
									ProbeID:      p.ID(),
									ProbeName:    p.Name(),
									Status:       domain.StatusFail,
									ErrorMessage: fmt.Sprintf("Tunnel initialization failed: %v", sErr),
									Diagnostic: &domain.DiagnosticInfo{
										Layer:            domain.LayerLocalEngine,
										InterceptionType: domain.InterceptLocalEngineError,
										Summary:          fmt.Sprintf("Xray local port bind failed: %v", sErr),
									},
								}
							}
							atomic.AddInt64(&stats.Stage2Failed, 1)
							if cfg.callbacks.OnItemUpdate != nil {
								cfg.callbacks.OnItemUpdate(rep.Clone())
							}
							if cfg.callbacks.OnStatsUpdate != nil {
								cfg.callbacks.OnStatsUpdate(snapshotStats(&stats, true))
							}
							return
						}

						inst := singleInstance[0]
						defer inst.Close()
						o.evaluateProxyProbes(ctx, cfg, rep, inst.SOCKS5Endpoint(), &stats)
					})
				}
				fbPool.Wait()
				continue
			}

			var chunkWg sync.WaitGroup
			for i, inst := range instances {
				rep := chunkReports[i]
				endpoint := inst.SOCKS5Endpoint()

				chunkWg.Add(1)
				go func(r *domain.ProxyEvaluationReport, ep string) {
					defer chunkWg.Done()
					o.evaluateProxyProbes(ctx, cfg, r, ep, &stats)
				}(rep, endpoint)
			}

			chunkWg.Wait()

			// Teardown instances
			for _, inst := range instances {
				_ = inst.Close()
			}
		}
	}

	return reports, nil
}

func (o *Orchestrator) evaluateProxyProbes(
	ctx context.Context,
	cfg runConfig,
	r *domain.ProxyEvaluationReport,
	endpoint string,
	stats *domain.ScanSessionStats,
) {
	var probeWg sync.WaitGroup
	var resultsMu sync.Mutex

	hasAIPass := false

	timeoutMs := cfg.probeTimeout
	if timeoutMs <= 0 {
		timeoutMs = 8000
	}
	probeCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()
	probeCtx = context.WithValue(probeCtx, "config_id", r.Config.ID)

	for _, p := range cfg.probes {
		probe := p
		probeWg.Add(1)

		go func() {
			defer probeWg.Done()

			var res domain.ProbeResult
			var extractedIP *domain.IPEnrichment

			// Single-shot IP probe avoids issuing duplicate external IP-intel requests per node
			if ipProbe, ok := probe.(ipResultProbe); ok {
				res, extractedIP = ipProbe.EvaluateWithIP(probeCtx, endpoint)
			} else {
				res = probe.Evaluate(probeCtx, endpoint)
				if enricher, ok := probe.(legacyIPEnricher); ok && res.Status == domain.StatusPass {
					if ipInfo, err := enricher.ExtractIPInfo(probeCtx, endpoint); err == nil {
						extractedIP = &ipInfo
					}
				}
			}

			resultsMu.Lock()
			r.ProbeResults[probe.ID()] = res
			// Only actual AI service probes qualify a node for AI-Clean status (metadata/speed probes are auxiliary)
			if probe.ID() != "ipleak" && probe.ID() != "speedtest" && res.Status == domain.StatusPass {
				hasAIPass = true
			}
			if extractedIP != nil {
				r.IPInfo = *extractedIP
			}
			snapshot := r.Clone()
			resultsMu.Unlock()

			if cfg.callbacks.OnItemUpdate != nil {
				cfg.callbacks.OnItemUpdate(snapshot)
			}
		}()
	}

	probeWg.Wait()

	// Stage 2B: Conditional Speedtest (ONLY if at least one AI service passed and parent scan is not canceled)
	// Derived from parent ctx (NOT probeCtx) so a slow/timed-out Stage 2A probe cannot starve Speedtest.
	if ctx.Err() == nil && cfg.enableSpeedtest && hasAIPass && cfg.speedProbe != nil {
		speedCtx, speedCancel := context.WithTimeout(ctx, 12*time.Second)
		speedRes := cfg.speedProbe.Evaluate(speedCtx, endpoint)
		speedCancel()

		resultsMu.Lock()
		r.ProbeResults[cfg.speedProbe.ID()] = speedRes
		if speedRes.Status == domain.StatusPass {
			var mbps float64
			if _, sErr := fmt.Sscanf(speedRes.ErrorMessage, "%f Mbps", &mbps); sErr == nil {
				r.DownloadSpeedMbps = mbps
			}
		}
		snapshot := r.Clone()
		resultsMu.Unlock()

		if cfg.callbacks.OnItemUpdate != nil {
			cfg.callbacks.OnItemUpdate(snapshot)
		}
	}

	resultsMu.Lock()
	r.State = domain.StateComplete
	r.IsClean = hasAIPass

	if hasAIPass {
		atomic.AddInt64(&stats.Stage2Clean, 1)
	} else {
		atomic.AddInt64(&stats.Stage2Failed, 1)
	}
	finalSnapshot := r.Clone()
	resultsMu.Unlock()

	if cfg.callbacks.OnItemUpdate != nil {
		cfg.callbacks.OnItemUpdate(finalSnapshot)
	}
	if cfg.callbacks.OnStatsUpdate != nil {
		cfg.callbacks.OnStatsUpdate(snapshotStats(stats, true))
	}
}
