package ingestion

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"cips/internal/domain"
)

// BuildSubscriptionCandidateURLs expands GitHub raw/blob URLs with automatic jsDelivr CDN mirror fallbacks.
func BuildSubscriptionCandidateURLs(subURL string) []string {
	subURL = strings.TrimSpace(subURL)
	if subURL == "" {
		return nil
	}

	candidates := make([]string, 0, 3)
	addUnique := func(u string) {
		for _, existing := range candidates {
			if existing == u {
				return
			}
		}
		candidates = append(candidates, u)
	}

	parsed, err := url.Parse(subURL)
	if err != nil {
		return []string{subURL}
	}

	host := strings.ToLower(parsed.Hostname())
	parts := strings.Split(strings.TrimPrefix(parsed.Path, "/"), "/")

	switch host {
	case "raw.githubusercontent.com":
		// Format: /<owner>/<repo>/<branch>/<path...> or /<owner>/<repo>/refs/heads/<branch>/<path...>
		addUnique(subURL)
		if len(parts) >= 4 {
			owner, repo := parts[0], parts[1]
			var branch, filePath string
			if len(parts) >= 6 && parts[2] == "refs" && (parts[3] == "heads" || parts[3] == "tags") {
				branch = parts[4]
				filePath = strings.Join(parts[5:], "/")
			} else {
				branch = parts[2]
				filePath = strings.Join(parts[3:], "/")
			}
			if branch != "" && filePath != "" {
				addUnique(fmt.Sprintf("https://cdn.jsdelivr.net/gh/%s/%s@%s/%s", owner, repo, branch, filePath))
			}
		}

	case "github.com":
		// Format: /<owner>/<repo>/blob/<branch>/<path...> or /<owner>/<repo>/raw/<branch>/<path...>
		if len(parts) >= 5 && (parts[2] == "blob" || parts[2] == "raw") {
			owner, repo, branch := parts[0], parts[1], parts[3]
			filePath := strings.Join(parts[4:], "/")
			addUnique(fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s/%s", owner, repo, branch, filePath))
			addUnique(fmt.Sprintf("https://cdn.jsdelivr.net/gh/%s/%s@%s/%s", owner, repo, branch, filePath))
		} else {
			addUnique(subURL)
		}

	default:
		addUnique(subURL)
	}

	return candidates
}

// FetchSubscription retrieves a remote subscription URL (with jsDelivr mirror fallback for GitHub links),
// decodes base64 if needed, and returns extracted configs.
func FetchSubscription(ctx context.Context, subURL string) ([]domain.ProxyConfig, int, error) {
	urls := BuildSubscriptionCandidateURLs(subURL)
	if len(urls) == 0 {
		return nil, 0, fmt.Errorf("subscription URL cannot be empty")
	}

	client := &http.Client{Timeout: 20 * time.Second}
	var lastErr error

	for _, candidateURL := range urls {
		reqCtx, cancel := context.WithTimeout(ctx, 18*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, "GET", candidateURL, nil)
		if err != nil {
			cancel()
			lastErr = fmt.Errorf("invalid subscription url: %w", err)
			continue
		}

		req.Header.Set("User-Agent", "v2rayN/6.23 CIPS-Fetcher/1.0")
		req.Header.Set("Accept", "*/*")

		resp, err := client.Do(req)
		if err != nil {
			cancel()
			lastErr = fmt.Errorf("failed to fetch %s: %w", candidateURL, err)
			continue
		}

		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			cancel()
			lastErr = fmt.Errorf("subscription server %s returned HTTP %d", candidateURL, resp.StatusCode)
			continue
		}

		bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 20*1024*1024))
		_ = resp.Body.Close()
		cancel()
		if err != nil {
			lastErr = fmt.Errorf("failed to read subscription response: %w", err)
			continue
		}

		rawText := string(bodyBytes)

		// If content is base64 encoded, decode it
		trimmed := strings.TrimSpace(rawText)
		if !strings.Contains(trimmed, "://") {
			if decoded, err := decodeBase64Flexible(trimmed); err == nil {
				rawText = string(decoded)
			}
		}

		configs, total := ExtractAndDeduplicate(rawText)
		return configs, total, nil
	}

	return nil, 0, lastErr
}
