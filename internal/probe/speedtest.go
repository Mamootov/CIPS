package probe

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	http "github.com/bogdanfinn/fhttp"

	"cips/internal/domain"
)

// SpeedtestProbe performs low-bandwidth download speed measurement via Cloudflare Anycast edge.
type SpeedtestProbe struct {
	maxBytes int64
	timeout  time.Duration
	baseURL  string
}

// NewSpeedtestProbe creates a speed test probe with bounded byte payload and strict deadline.
func NewSpeedtestProbe(maxBytes int, timeoutMs int) *SpeedtestProbe {
	if maxBytes <= 0 {
		maxBytes = 3 * 1024 * 1024 // 3 MB default
	}
	if timeoutMs <= 0 {
		timeoutMs = 3000 // 3 seconds default
	}
	return &SpeedtestProbe{
		maxBytes: int64(maxBytes),
		timeout:  time.Duration(timeoutMs) * time.Millisecond,
		baseURL:  "https://speed.cloudflare.com",
	}
}

func (p *SpeedtestProbe) ID() string {
	return "speedtest"
}

func (p *SpeedtestProbe) Name() string {
	return "Download Speed"
}

func (p *SpeedtestProbe) Evaluate(ctx context.Context, proxyEndpoint string) domain.ProbeResult {
	start := time.Now()

	mbps, err := p.MeasureSpeed(ctx, proxyEndpoint)
	latency := time.Since(start).Milliseconds()

	if err != nil {
		return domain.ProbeResult{
			ProbeID:      p.ID(),
			ProbeName:    p.Name(),
			Status:       domain.StatusFail,
			LatencyMs:    latency,
			ErrorMessage: err.Error(),
		}
	}

	return domain.ProbeResult{
		ProbeID:      p.ID(),
		ProbeName:    p.Name(),
		Status:       domain.StatusPass,
		HTTPCode:     200,
		LatencyMs:    latency,
		ErrorMessage: fmt.Sprintf("%.2f Mbps", mbps),
	}
}

// calculateMbps converts transferred bytes and transfer duration into rounded Mbps.
func calculateMbps(totalBytes int64, elapsedSeconds float64) (float64, error) {
	if elapsedSeconds <= 0 || totalBytes < 10*1024 { // Minimum 10 KB to calculate meaningful speed
		return 0, fmt.Errorf("insufficient data transferred (under 10KB)")
	}
	// Mbps = (Bytes * 8) / (ElapsedSeconds * 1,000,000)
	mbps := (float64(totalBytes) * 8.0) / (elapsedSeconds * 1000000.0)
	return math.Round(mbps*100) / 100, nil
}

// MeasureSpeed downloads up to maxBytes or until the transfer deadline expires, returning throughput in Mbps.
// Transfer timing starts after HTTP response headers arrive so SOCKS5/TLS handshake and TTFB do not skew throughput.
func (p *SpeedtestProbe) MeasureSpeed(ctx context.Context, proxyEndpoint string) (float64, error) {
	// Allow separate handshake headroom beyond the payload transfer window
	clientTimeout := p.timeout + 4*time.Second
	client, err := BuildTLSClient(proxyEndpoint, clientTimeout)
	if err != nil {
		return 0, err
	}

	reqCtx, cancel := context.WithTimeout(ctx, clientTimeout)
	defer cancel()

	base := strings.TrimRight(p.baseURL, "/")
	if base == "" {
		base = "https://speed.cloudflare.com"
	}
	downloadURL := fmt.Sprintf("%s/__down?bytes=%d", base, p.maxBytes)
	req, err := http.NewRequestWithContext(reqCtx, "GET", downloadURL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 Chrome/124.0.0.0")

	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("speedtest HTTP %d", resp.StatusCode)
	}

	// Start timing strictly when payload streaming begins (post-TTFB)
	startTime := time.Now()
	transferDeadline := startTime.Add(p.timeout)

	// Cancel reading if the transfer window elapses while blocked inside resp.Body.Read
	transferTimer := time.AfterFunc(p.timeout, cancel)
	defer transferTimer.Stop()

	buf := make([]byte, 32*1024)
	var totalBytes int64

	for {
		if reqCtx.Err() != nil || time.Now().After(transferDeadline) || totalBytes >= p.maxBytes {
			break
		}
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			totalBytes += int64(n)
		}
		if rErr != nil {
			break
		}
	}

	elapsed := time.Since(startTime).Seconds()
	return calculateMbps(totalBytes, elapsed)
}
