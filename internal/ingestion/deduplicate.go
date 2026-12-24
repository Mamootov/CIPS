package ingestion

import (
	"bufio"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"cips/internal/domain"
)

// Match explicit proxy schemes in free-form text (never match generic web http/https links embedded in comments/remarks).
var uriPattern = regexp.MustCompile(`(?i)(vless|vmess|trojan|ss|socks5|socks)://[^\s"'<>]+`)

// isStandaloneHTTPProxy returns true only when an entire line is an explicit HTTP/HTTPS proxy endpoint
// (with an explicit numeric port and no web path/query like https://t.me/channel or https://github.com/user/repo).
func isStandaloneHTTPProxy(line string) bool {
	lower := strings.ToLower(line)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return false
	}
	if strings.ContainsAny(line, " \t") {
		return false
	}
	u, err := url.Parse(line)
	if err != nil || u.Hostname() == "" || u.Port() == "" {
		return false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port <= 0 || port > 65535 {
		return false
	}
	if u.Path != "" && u.Path != "/" {
		return false
	}
	if u.RawQuery != "" {
		return false
	}
	return true
}

// ExtractAndDeduplicate parses all proxy URIs in the input string and removes duplicate nodes.
func ExtractAndDeduplicate(content string) ([]domain.ProxyConfig, int) {
	seen := make(map[string]bool)
	var configs []domain.ProxyConfig
	totalFound := 0

	scanner := bufio.NewScanner(strings.NewReader(content))
	// Support long lines (e.g. large base64 vmess/sub strings up to 1MB per line)
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "#") {
			continue
		}

		matches := uriPattern.FindAllString(line, -1)
		if len(matches) == 0 && isStandaloneHTTPProxy(line) {
			matches = []string{line}
		}

		for _, rawURI := range matches {
			totalFound++
			cfg, err := ParseURI(rawURI)
			if err != nil {
				continue
			}

			if !seen[cfg.ID] {
				seen[cfg.ID] = true
				configs = append(configs, cfg)
			}
		}
	}

	return configs, totalFound
}
