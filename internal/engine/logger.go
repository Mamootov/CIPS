package engine

import (
	"bufio"
	"bytes"
	"fmt"
	"strings"
	"sync"
)

// RollingLogBuffer captures and stores the last N lines of subprocess stderr/stdout.
type RollingLogBuffer struct {
	mu       sync.RWMutex
	maxLines int
	lines    []string
}

// NewRollingLogBuffer creates a thread-safe ring buffer.
func NewRollingLogBuffer(maxLines int) *RollingLogBuffer {
	if maxLines <= 0 {
		maxLines = 500
	}
	return &RollingLogBuffer{
		maxLines: maxLines,
		lines:    make([]string, 0, maxLines),
	}
}

// Write implements io.Writer.
func (b *RollingLogBuffer) Write(p []byte) (n int, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	scanner := bufio.NewScanner(bytes.NewReader(p))
	for scanner.Scan() {
		line := scanner.Text()
		if len(b.lines) >= b.maxLines {
			b.lines = b.lines[1:]
		}
		b.lines = append(b.lines, line)
	}

	return len(p), nil
}

// Lines returns a snapshot of stored log lines.
func (b *RollingLogBuffer) Lines() []string {
	b.mu.RLock()
	defer b.mu.RUnlock()

	out := make([]string, len(b.lines))
	copy(out, b.lines)
	return out
}

// Clear resets stored log lines (e.g. between fresh scan sessions).
func (b *RollingLogBuffer) Clear() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lines = b.lines[:0]
}

// GetLogsForPort searches stored lines for mentions of port (or general recent warnings/errors) and returns the last N lines.
func (b *RollingLogBuffer) GetLogsForPort(port int, maxLines int) []string {
	if maxLines <= 0 {
		maxLines = 3
	}
	b.mu.RLock()
	defer b.mu.RUnlock()

	var matched []string
	if port > 0 {
		portPattern := fmt.Sprintf(":%d", port)
		inboundUnderscore := fmt.Sprintf("inbound_%d", port)
		outboundUnderscore := fmt.Sprintf("outbound_%d", port)
		inboundHyphen := fmt.Sprintf("inbound-%d", port)

		for _, line := range b.lines {
			if strings.Contains(line, portPattern) ||
				strings.Contains(line, inboundUnderscore) ||
				strings.Contains(line, outboundUnderscore) ||
				strings.Contains(line, inboundHyphen) {
				matched = append(matched, line)
			}
		}
	}

	// If no port-specific line found, capture only the most recent general warning/error lines
	// that are NOT explicitly scoped to a different inbound/outbound port.
	if len(matched) == 0 {
		for i := len(b.lines) - 1; i >= 0 && len(matched) < maxLines; i-- {
			line := b.lines[i]
			if strings.Contains(line, "inbound_") || strings.Contains(line, "outbound_") || strings.Contains(line, "inbound-") {
				continue
			}
			lower := strings.ToLower(line)
			if strings.Contains(lower, "failed") || strings.Contains(lower, "error") || strings.Contains(lower, "refused") || strings.Contains(lower, "warning") {
				matched = append([]string{line}, matched...)
			}
		}
	}

	if len(matched) > maxLines {
		matched = matched[len(matched)-maxLines:]
	}
	return matched
}

// GetLogsSnippetForPort returns a single formatted string of recent logs for port.
func (b *RollingLogBuffer) GetLogsSnippetForPort(port int) string {
	lines := b.GetLogsForPort(port, 3)
	return strings.Join(lines, "\n")
}

// GlobalEngineLog captures core subprocess logs across runs.
var GlobalEngineLog = NewRollingLogBuffer(500)
