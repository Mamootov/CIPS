package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"cips/internal/domain"
	"cips/internal/pipeline"
)

type noopEngine struct{}

func (n *noopEngine) StartPool(ctx context.Context, configs []domain.ProxyConfig) ([]domain.EngineInstance, error) {
	return nil, nil
}
func (n *noopEngine) Ping(ctx context.Context, cfg domain.ProxyConfig, timeoutMs int) (int64, error) {
	return 10, nil
}
func (n *noopEngine) Shutdown() error { return nil }

func TestHandleIngestSubscriptionAndExportFormats(t *testing.T) {
	// Local mock GitHub-like subscription server returning Base64 with mixed links + web URL noise
	subRaw := strings.Join([]string{
		"# https://t.me/fake_channel",
		"https://github.com/barry-far/v2ray-config",
		"vless://11111111-1111-1111-1111-111111111111@1.1.1.1:443?security=tls&type=ws&host=a.com&path=/#DE-Fast",
		"vless://22222222-2222-2222-2222-222222222222@2.2.2.2:443?security=tls&type=ws&host=b.com&path=/#US-Res",
	}, "\n")
	subSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString([]byte(subRaw))))
	}))
	defer subSrv.Close()

	orch := pipeline.NewOrchestrator(&noopEngine{}, nil, 5, 1000, 1000, pipeline.OrchestratorCallbacks{})
	bc := NewSSEBroadcaster()
	sc := &ServerContext{
		reports:      make(map[string]*domain.ProxyEvaluationReport),
		orchestrator: orch,
		broadcaster:  bc,
	}

	// 1. Test POST /api/ingest with subscription_url
	body, _ := json.Marshal(map[string]string{"subscription_url": subSrv.URL})
	req := httptest.NewRequest(http.MethodPost, "/api/ingest", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	sc.HandleIngest(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 on ingest, got %d: %s", rr.Code, rr.Body.String())
	}
	var ingestResp struct {
		TotalParsed      int                  `json:"total_parsed"`
		UniqueCandidates int                  `json:"unique_candidates"`
		Configs          []domain.ProxyConfig `json:"configs"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &ingestResp); err != nil {
		t.Fatalf("invalid ingest json: %v", err)
	}
	if ingestResp.UniqueCandidates != 2 {
		t.Fatalf("expected 2 proxy configs (ignoring github/telegram links), got %d", ingestResp.UniqueCandidates)
	}

	// Mark both clean with distinct attributes for export filter testing
	r0 := domain.NewReport(ingestResp.Configs[0])
	r0.IsClean = true
	r0.State = domain.StateComplete
	r0.DownloadSpeedMbps = 48.0
	r0.IPInfo = domain.IPEnrichment{CountryCode: "DE", ISP: "Hetzner", ConnectionType: "Data Center"}
	r0.ProbeResults["gemini"] = domain.ProbeResult{ProbeID: "gemini", Status: domain.StatusPass}
	sc.UpdateReport(r0)

	r1 := domain.NewReport(ingestResp.Configs[1])
	r1.IsClean = true
	r1.State = domain.StateComplete
	r1.DownloadSpeedMbps = 15.0
	r1.IPInfo = domain.IPEnrichment{CountryCode: "US", ISP: "AT&T", ConnectionType: "Residential"}
	r1.ProbeResults["chatgpt"] = domain.ProbeResult{ProbeID: "chatgpt", Status: domain.StatusPass}
	sc.UpdateReport(r1)

	// 2. Concurrent /api/export + /api/session under -race!
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			sc.HandleExport(rec, httptest.NewRequest(http.MethodGet, "/api/export?format=sub&filter=clean", nil))
			if rec.Code != http.StatusOK {
				t.Errorf("export sub failed: %d", rec.Code)
			}
			decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rec.Body.String()))
			if err != nil {
				t.Errorf("format=sub must return valid base64: %v", err)
			}
			if !strings.Contains(string(decoded), "1.1.1.1:443") || !strings.Contains(string(decoded), "2.2.2.2:443") {
				t.Errorf("decoded sub missing clean nodes: %s", string(decoded))
			}
		}()
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			sc.HandleSessionState(rec, httptest.NewRequest(http.MethodGet, "/api/session", nil))
			if rec.Code != http.StatusOK {
				t.Errorf("session state failed: %d", rec.Code)
			}
		}()
	}
	wg.Wait()

	// 3. Verify preset filters: speed, residential, europe
	checkRawFilter := func(filter, expectPresent, expectAbsent string) {
		t.Helper()
		rec := httptest.NewRecorder()
		sc.HandleExport(rec, httptest.NewRequest(http.MethodGet, "/api/export?format=raw&filter="+filter, nil))
		out := rec.Body.String()
		if !strings.Contains(out, expectPresent) || strings.Contains(out, expectAbsent) {
			t.Errorf("filter=%s mismatch: got %q", filter, out)
		}
	}
	checkRawFilter("speed", "1.1.1.1:443", "2.2.2.2:443")
	checkRawFilter("residential", "2.2.2.2:443", "1.1.1.1:443")
	checkRawFilter("europe", "1.1.1.1:443", "2.2.2.2:443")
}
