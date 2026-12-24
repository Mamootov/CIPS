package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"cips/internal/domain"
	"cips/internal/engine"
	"cips/internal/exporter"
	"cips/internal/ingestion"
	"cips/internal/pipeline"
	"cips/internal/probe"
)

// ServerContext encapsulates shared state for HTTP handlers.
type ServerContext struct {
	mu           sync.RWMutex
	candidates   []domain.ProxyConfig
	reports      map[string]*domain.ProxyEvaluationReport
	orchestrator *pipeline.Orchestrator
	broadcaster  *SSEBroadcaster
	lastSession  *domain.ScanSessionStats
	origin       domain.IPEnrichment
}

// NewServerContext initializes state and asynchronously discovers host egress origin.
func NewServerContext(orch *pipeline.Orchestrator, bc *SSEBroadcaster) *ServerContext {
	sc := &ServerContext{
		reports:      make(map[string]*domain.ProxyEvaluationReport),
		orchestrator: orch,
		broadcaster:  bc,
		origin: domain.IPEnrichment{
			CountryCode: "IR",
			CountryName: "Iran",
			City:        "Tehran",
			Latitude:    35.6892,
			Longitude:   51.3890,
			Success:     true,
		},
	}

	go func() {
		detected := probe.DetectHostOrigin(context.Background())
		sc.mu.Lock()
		sc.origin = detected
		sc.mu.Unlock()
	}()

	return sc
}

// UpdateReport safely updates a single evaluation report in real-time.
func (sc *ServerContext) UpdateReport(report *domain.ProxyEvaluationReport) {
	if report == nil {
		return
	}
	cloned := report.Clone()
	if cloned.IsClean && cloned.EnrichedURI == "" {
		cloned.EnrichedURI = exporter.EnrichProxyRemark(cloned)
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.reports[cloned.Config.ID] = cloned
}

// HandleIngest processes file uploads, pasted text, or subscription URLs.
func (sc *ServerContext) HandleIngest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var newConfigs []domain.ProxyConfig
	var totalParsed int

	contentType := r.Header.Get("Content-Type")

	// 1. File Upload (multipart)
	if stringsHasPrefix(contentType, "multipart/form-data") {
		file, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, fmt.Sprintf("invalid file upload: %v", err), http.StatusBadRequest)
			return
		}
		defer file.Close()

		content, err := io.ReadAll(file)
		if err != nil {
			http.Error(w, "failed to read uploaded file", http.StatusInternalServerError)
			return
		}
		newConfigs, totalParsed = ingestion.ExtractAndDeduplicate(string(content))

	} else {
		// 2. JSON Body (raw text or subscription URL)
		var payload struct {
			Text            string `json:"text"`
			SubscriptionURL string `json:"subscription_url"`
		}

		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "invalid json body", http.StatusBadRequest)
			return
		}

		if payload.SubscriptionURL != "" {
			ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
			defer cancel()

			cfgs, total, err := ingestion.FetchSubscription(ctx, payload.SubscriptionURL)
			if err != nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadGateway)
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"error": err.Error()})
				return
			}
			newConfigs = cfgs
			totalParsed = total
		} else if payload.Text != "" {
			newConfigs, totalParsed = ingestion.ExtractAndDeduplicate(payload.Text)
		}
	}

	sc.mu.Lock()
	seen := make(map[string]bool)
	for _, c := range sc.candidates {
		seen[c.ID] = true
	}

	for _, c := range newConfigs {
		if !seen[c.ID] {
			seen[c.ID] = true
			sc.candidates = append(sc.candidates, c)
			sc.reports[c.ID] = domain.NewReport(c)
		}
	}
	allCount := len(sc.candidates)
	sc.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"total_parsed":      totalParsed,
		"unique_candidates": allCount,
		"configs":           newConfigs,
	})
}

// HandleScanStart initiates the background two-stage scan.
func (sc *ServerContext) HandleScanStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if sc.orchestrator.IsRunning() {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"error": "a scan is already in progress",
		})
		return
	}

	var req struct {
		Concurrency     int                      `json:"concurrency"`
		Stage1TimeoutMs int                      `json:"stage1_timeout_ms"`
		Stage2TimeoutMs int                      `json:"stage2_timeout_ms"`
		EnableSpeedtest bool                     `json:"enable_speedtest"`
		SpeedtestBytes  int                      `json:"speedtest_bytes"`
		Services        []string                 `json:"services"`
		CustomProbes    []domain.ProbeDefinition `json:"custom_probes"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	if req.Stage2TimeoutMs <= 0 {
		req.Stage2TimeoutMs = 8000
	}

	sc.mu.RLock()
	candidates := make([]domain.ProxyConfig, len(sc.candidates))
	copy(candidates, sc.candidates)
	sc.mu.RUnlock()

	if len(candidates) == 0 {
		http.Error(w, "no candidates to scan", http.StatusBadRequest)
		return
	}

	if req.Concurrency > 0 {
		sc.orchestrator.SetConcurrency(req.Concurrency)
	}
	if req.Stage1TimeoutMs > 0 || req.Stage2TimeoutMs > 0 {
		sc.orchestrator.SetTimeouts(req.Stage1TimeoutMs, req.Stage2TimeoutMs)
	}

	// Build dynamic probe suite based on user selection
	activeProbes := probe.BuildProbeSuite(req.Services, req.CustomProbes, req.Stage2TimeoutMs)
	sc.orchestrator.SetProbes(activeProbes)

	if req.SpeedtestBytes <= 0 {
		req.SpeedtestBytes = 3 * 1024 * 1024 // 3MB default
	}
	speedP := probe.NewSpeedtestProbe(req.SpeedtestBytes, 3000)
	sc.orchestrator.SetSpeedOptions(req.EnableSpeedtest, speedP)

	// Clear stale Xray stderr logs from previous sessions to prevent diagnostic cross-contamination
	engine.GlobalEngineLog.Clear()

	go func() {
		reports, err := sc.orchestrator.Execute(context.Background(), candidates)
		if err != nil && err != context.Canceled {
			return
		}

		sc.mu.Lock()
		for _, rep := range reports {
			if rep != nil && rep.Config.ID != "" {
				cloned := rep.Clone()
				if cloned.IsClean && cloned.EnrichedURI == "" {
					cloned.EnrichedURI = exporter.EnrichProxyRemark(cloned)
				}
				sc.reports[cloned.Config.ID] = cloned
			}
		}
		sc.mu.Unlock()

		if sc.broadcaster != nil {
			sc.broadcaster.BroadcastEvent("scan_complete", map[string]interface{}{
				"status": "complete",
				"total":  len(reports),
			})
		}
	}()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "started",
		"targets": len(candidates),
	})
}

// HandleScanCancel aborts active scanning.
func (sc *ServerContext) HandleScanCancel(w http.ResponseWriter, r *http.Request) {
	sc.orchestrator.Cancel()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"status": "cancelled"})
}

// HandleExport returns clean subscription text (raw or Base64) or JSON telemetry with optional filters.
func (sc *ServerContext) HandleExport(w http.ResponseWriter, r *http.Request) {
	sc.mu.RLock()
	defer sc.mu.RUnlock()

	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	filterType := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("filter")))
	requiredProbe := strings.TrimSpace(r.URL.Query().Get("required_probe"))

	reportList := make([]*domain.ProxyEvaluationReport, 0, len(sc.reports))
	for _, rep := range sc.reports {
		reportList = append(reportList, rep)
	}

	if format == "json" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=cips-session-%d.json", time.Now().Unix()))
		if filterType != "" && filterType != "all" {
			filtered := exporter.FilterReports(reportList, filterType, requiredProbe)
			filteredMap := make(map[string]*domain.ProxyEvaluationReport, len(filtered))
			for _, rep := range filtered {
				filteredMap[rep.Config.ID] = rep
			}
			_ = json.NewEncoder(w).Encode(filteredMap)
			return
		}
		_ = json.NewEncoder(w).Encode(sc.reports)
		return
	}

	subContent := exporter.GenerateFilteredSubscription(reportList, filterType, requiredProbe)

	if format == "sub" || format == "base64" {
		encoded := base64.StdEncoding.EncodeToString([]byte(subContent))
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=clean_sub_b64_%d.txt", time.Now().Unix()))
		_, _ = w.Write([]byte(encoded))
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=clean_sub_%d.txt", time.Now().Unix()))
	_, _ = w.Write([]byte(subContent))
}

// HandleSessionState returns all currently loaded reports and scan status for persistence across page refreshes.
func (sc *ServerContext) HandleSessionState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	sc.mu.RLock()
	defer sc.mu.RUnlock()

	reportsList := make([]*domain.ProxyEvaluationReport, 0, len(sc.reports))
	for _, rep := range sc.reports {
		reportsList = append(reportsList, rep)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"reports":    reportsList,
		"total":      len(sc.candidates),
		"is_running": sc.orchestrator.IsRunning(),
		"origin":     sc.origin,
	})
}

// HandleOrigin returns the detected direct egress IP and location of the host running CIPS.
func (sc *ServerContext) HandleOrigin(w http.ResponseWriter, r *http.Request) {
	sc.mu.RLock()
	orig := sc.origin
	sc.mu.RUnlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(orig)
}

// HandleReset clears all loaded candidates and reports from memory.
func (sc *ServerContext) HandleReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if sc.orchestrator.IsRunning() {
		sc.orchestrator.Cancel()
	}

	sc.mu.Lock()
	sc.candidates = nil
	sc.reports = make(map[string]*domain.ProxyEvaluationReport)
	sc.mu.Unlock()

	engine.GlobalEngineLog.Clear()

	sc.broadcaster.BroadcastStats(domain.ScanSessionStats{
		TotalIngested: 0,
		Deduplicated:  0,
		IsRunning:     false,
	})

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "cleared",
	})
}

func stringsHasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[0:len(prefix)] == prefix
}
