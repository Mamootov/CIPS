package exporter

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"cips/internal/domain"
)

// SessionLog represents the complete persisted telemetry artifact.
type SessionLog struct {
	SessionID       string                                   `json:"session_id"`
	GeneratedAt     string                                   `json:"generated_at"`
	DurationSeconds float64                                  `json:"duration_seconds"`
	Summary         domain.ScanSessionStats                  `json:"summary"`
	Configurations  map[string]*domain.ProxyEvaluationReport `json:"configurations"`
}

// WriteSessionLog persists structured telemetry to a timestamped JSON file inside outputDir,
// or directly to outputDir if it ends with ".json".
func WriteSessionLog(stats domain.ScanSessionStats, reports map[string]*domain.ProxyEvaluationReport, outputDir string) (string, error) {
	var filePath string
	trimmed := strings.TrimSpace(outputDir)
	if trimmed == "" {
		filePath = fmt.Sprintf("session-%s.json", time.Now().Format("20060102-150405"))
	} else if strings.HasSuffix(strings.ToLower(trimmed), ".json") {
		filePath = trimmed
		parentDir := filepath.Dir(filePath)
		if parentDir != "" && parentDir != "." {
			if err := os.MkdirAll(parentDir, 0755); err != nil {
				return "", fmt.Errorf("failed to create log directory: %w", err)
			}
		}
	} else {
		if err := os.MkdirAll(trimmed, 0755); err != nil {
			return "", fmt.Errorf("failed to create log directory: %w", err)
		}
		filename := fmt.Sprintf("session-%s.json", time.Now().Format("20060102-150405"))
		filePath = filepath.Join(trimmed, filename)
	}

	var duration float64
	if stats.StartTime > 0 {
		duration = float64(time.Now().Unix() - stats.StartTime)
		if duration < 0 {
			duration = 0
		}
	}

	logObj := SessionLog{
		SessionID:       stats.SessionID,
		GeneratedAt:     time.Now().UTC().Format(time.RFC3339),
		DurationSeconds: duration,
		Summary:         stats,
		Configurations:  reports,
	}

	data, err := json.MarshalIndent(logObj, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal session telemetry: %w", err)
	}

	if err := os.WriteFile(filePath, data, 0644); err != nil {
		return "", fmt.Errorf("failed to write session log: %w", err)
	}

	return filePath, nil
}
