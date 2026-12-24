package pipeline

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"cips/internal/domain"
)

type mockInstance struct {
	ep     string
	cfg    domain.ProxyConfig
	closed atomic.Int32
}

func (m *mockInstance) SOCKS5Endpoint() string   { return m.ep }
func (m *mockInstance) Config() domain.ProxyConfig { return m.cfg }
func (m *mockInstance) Close() error {
	m.closed.Add(1)
	return nil
}

type mockEngine struct {
	failBatch bool
	poolCalls atomic.Int32
}

func (e *mockEngine) StartPool(ctx context.Context, configs []domain.ProxyConfig) ([]domain.EngineInstance, error) {
	e.poolCalls.Add(1)
	if e.failBatch && len(configs) > 1 {
		return nil, errors.New("poisoned batch")
	}
	res := make([]domain.EngineInstance, len(configs))
	for i, c := range configs {
		res[i] = &mockInstance{ep: "127.0.0.1:29999", cfg: c}
	}
	return res, nil
}
func (e *mockEngine) Ping(ctx context.Context, cfg domain.ProxyConfig, timeoutMs int) (int64, error) {
	return FastPing(ctx, cfg, timeoutMs)
}
func (e *mockEngine) Shutdown() error { return nil }

type mockAIProbe struct {
	id    string
	delay time.Duration
	pass  bool
}

func (p *mockAIProbe) ID() string   { return p.id }
func (p *mockAIProbe) Name() string { return p.id }
func (p *mockAIProbe) Evaluate(ctx context.Context, ep string) domain.ProbeResult {
	select {
	case <-time.After(p.delay):
	case <-ctx.Done():
		return domain.ProbeResult{ProbeID: p.id, ProbeName: p.id, Status: domain.StatusFail, ErrorMessage: ctx.Err().Error()}
	}
	st := domain.StatusFail
	if p.pass {
		st = domain.StatusPass
	}
	return domain.ProbeResult{ProbeID: p.id, ProbeName: p.id, Status: st, HTTPCode: 200, LatencyMs: 12}
}

type mockSingleShotIPProbe struct {
	calls atomic.Int32
}

func (p *mockSingleShotIPProbe) ID() string   { return "ipleak" }
func (p *mockSingleShotIPProbe) Name() string { return "IP Intelligence" }
func (p *mockSingleShotIPProbe) Evaluate(ctx context.Context, ep string) domain.ProbeResult {
	res, _ := p.EvaluateWithIP(ctx, ep)
	return res
}
func (p *mockSingleShotIPProbe) EvaluateWithIP(ctx context.Context, ep string) (domain.ProbeResult, *domain.IPEnrichment) {
	p.calls.Add(1)
	return domain.ProbeResult{ProbeID: "ipleak", ProbeName: "IP Intelligence", Status: domain.StatusPass, HTTPCode: 200, LatencyMs: 5},
		&domain.IPEnrichment{ExitIP: "185.1.2.3", CountryCode: "DE", City: "Frankfurt", ISP: "Hetzner", Latitude: 50.11, Longitude: 8.68, Success: true}
}

type mockSpeedProbe struct {
	calls     atomic.Int32
	sawActive atomic.Bool
}

func (p *mockSpeedProbe) ID() string   { return "speedtest" }
func (p *mockSpeedProbe) Name() string { return "Download Speed" }
func (p *mockSpeedProbe) Evaluate(ctx context.Context, ep string) domain.ProbeResult {
	p.calls.Add(1)
	if ctx.Err() == nil {
		p.sawActive.Store(true)
	}
	return domain.ProbeResult{ProbeID: "speedtest", ProbeName: "Download Speed", Status: domain.StatusPass, HTTPCode: 200, ErrorMessage: "42.50 Mbps"}
}

func TestOrchestratorPipelineRaceSpeedCtxSingleIPAndFallback(t *testing.T) {
	// Real local listener so FastPing succeeds in <1ms (tests sub-1ms fix!)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			_ = c.Close()
		}
	}()
	alivePort := ln.Addr().(*net.TCPAddr).Port

	// Allocate a closed port for dead Stage 1 test
	deadLn, _ := net.Listen("tcp", "127.0.0.1:0")
	deadPort := deadLn.Addr().(*net.TCPAddr).Port
	_ = deadLn.Close()

	eng := &mockEngine{failBatch: true} // Forces bounded fallback path!
	ipProbe := &mockSingleShotIPProbe{}
	speedProbe := &mockSpeedProbe{}
	// Fast AI pass (10ms) + slow probe (250ms) with 120ms Stage 2A timeout -> probeCtx expires,
	// yet Stage 2B speedtest must STILL receive a live context!
	probes := []domain.IProbe{
		&mockAIProbe{id: "gemini", delay: 10 * time.Millisecond, pass: true},
		&mockAIProbe{id: "claude", delay: 250 * time.Millisecond, pass: false},
		ipProbe,
	}

	var statsUpdates atomic.Int32
	var itemUpdates atomic.Int32
	orch := NewOrchestrator(eng, probes, 4, 500, 120, OrchestratorCallbacks{
		OnStatsUpdate: func(s domain.ScanSessionStats) { statsUpdates.Add(1) },
		OnItemUpdate:  func(r *domain.ProxyEvaluationReport) { itemUpdates.Add(1) },
	})
	orch.SetSpeedOptions(true, speedProbe)

	candidates := []domain.ProxyConfig{
		{ID: "alive-1", Protocol: domain.ProtocolVLESS, Server: "127.0.0.1", Port: alivePort, Security: "none"},
		{ID: "alive-2", Protocol: domain.ProtocolVLESS, Server: "127.0.0.1", Port: alivePort, Security: "reality"},
		{ID: "dead-1", Protocol: domain.ProtocolVLESS, Server: "127.0.0.1", Port: deadPort, Security: "none"},
	}

	reports, err := orch.Execute(context.Background(), candidates)
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if len(reports) != 3 {
		t.Fatalf("expected 3 reports, got %d", len(reports))
	}

	if !reports[0].Stage1Passed || reports[0].Stage1LatencyMs < 1 {
		t.Errorf("expected alive-1 Stage1Passed with latency>=1, got passed=%v lat=%d", reports[0].Stage1Passed, reports[0].Stage1LatencyMs)
	}
	if !reports[0].IsClean || reports[0].DownloadSpeedMbps != 42.50 {
		t.Errorf("expected alive-1 clean with 42.50 Mbps, got clean=%v speed=%v", reports[0].IsClean, reports[0].DownloadSpeedMbps)
	}
	if reports[0].IPInfo.Latitude != 50.11 || reports[0].IPInfo.CountryCode != "DE" {
		t.Errorf("expected enriched IP info on alive-1, got %+v", reports[0].IPInfo)
	}
	if reports[2].State != domain.StateStage1Dead {
		t.Errorf("expected dead-1 state STAGE1_DEAD, got %s", reports[2].State)
	}
	if ipProbe.calls.Load() != 2 {
		t.Errorf("expected IP probe called ONCE per alive proxy (2 total), got %d", ipProbe.calls.Load())
	}
	if speedProbe.calls.Load() != 2 || !speedProbe.sawActive.Load() {
		t.Errorf("expected Speedtest to run with active context even after Stage 2A probeCtx expired (calls=%d active=%v)", speedProbe.calls.Load(), speedProbe.sawActive.Load())
	}
}
