package probe

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"cips/internal/domain"
)

func TestCalculateSpeedMbps(t *testing.T) {
	// 5 MB in 2 seconds = (5,000,000 * 8) / (2 * 1,000,000) = 20.00 Mbps
	mbps, err := calculateMbps(5000000, 2.0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mbps != 20.00 {
		t.Errorf("expected 20.00 Mbps, got %.2f", mbps)
	}

	// 1 MB in 1.5 seconds = 8,000,000 / 1,500,000 = 5.33 Mbps
	mbps2, err := calculateMbps(1000000, 1.5)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mbps2 != 5.33 {
		t.Errorf("expected 5.33 Mbps, got %.2f", mbps2)
	}

	// Under 10 KB should fail
	if _, err := calculateMbps(2048, 1.0); err == nil {
		t.Errorf("expected error for < 10KB transfer")
	}
}

func TestSpeedtestProbeDefaults(t *testing.T) {
	p := NewSpeedtestProbe(0, 0)
	if p.ID() != "speedtest" {
		t.Errorf("expected id speedtest, got %s", p.ID())
	}
	if p.maxBytes != 3*1024*1024 {
		t.Errorf("expected 3MB default, got %d", p.maxBytes)
	}
}

func TestSpeedtestProbeMeasureExcludesTTFB(t *testing.T) {
	payload := bytes.Repeat([]byte("A"), 256*1024) // 256 KB
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Simulate 250ms TTFB before headers/body
		time.Sleep(250 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	p := NewSpeedtestProbe(len(payload), 2000)
	p.baseURL = srv.URL

	res := p.Evaluate(context.Background(), "")
	if res.Status != domain.StatusPass {
		t.Fatalf("expected PASS on local speedtest server, got %+v", res)
	}
}
