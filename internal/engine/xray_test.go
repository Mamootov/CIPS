package engine

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"cips/internal/domain"
)

func TestBuildPoolConfigAllProtocolsAndTransports(t *testing.T) {
	xe := NewXrayEngine("")
	configs := []domain.ProxyConfig{
		{
			ID: "vless-reality", Protocol: domain.ProtocolVLESS, Server: "1.1.1.1", Port: 443,
			UUID: "550e8400-e29b-41d4-a716-446655440000", Security: "reality", SNI: "www.microsoft.com", Type: "tcp",
			ExtraParams: map[string]string{"pbk": "m7M6T9n_2u4kQ2N9iR3Q8q9wY4H7g6V3L8j5x0K2N1A", "sid": "1234", "flow": "xtls-rprx-vision", "fp": "firefox"},
		},
		{
			ID: "vless-ws-tls", Protocol: domain.ProtocolVLESS, Server: "104.16.1.1", Port: 443,
			UUID: "550e8400-e29b-41d4-a716-446655440001", Security: "tls", Host: "cdn.example.com", Path: "/ws", Type: "ws",
			ExtraParams: map[string]string{"alpn": "h2,http/1.1", "allowInsecure": "1"},
		},
		{
			ID: "vless-grpc", Protocol: domain.ProtocolVLESS, Server: "2.2.2.2", Port: 443,
			UUID: "550e8400-e29b-41d4-a716-446655440002", Security: "tls", SNI: "grpc.example.com", Type: "grpc",
			ExtraParams: map[string]string{"serviceName": "grpc-svc", "mode": "multi"},
		},
		{
			ID: "vless-httpupgrade", Protocol: domain.ProtocolVLESS, Server: "3.3.3.3", Port: 443,
			UUID: "550e8400-e29b-41d4-a716-446655440003", Security: "tls", Host: "hu.example.com", Path: "/up", Type: "httpupgrade",
		},
		{
			ID: "vless-xhttp", Protocol: domain.ProtocolVLESS, Server: "4.4.4.4", Port: 443,
			UUID: "550e8400-e29b-41d4-a716-446655440004", Security: "tls", Host: "xh.example.com", Path: "/xhttp", Type: "xhttp",
			ExtraParams: map[string]string{"mode": "auto"},
		},
		{
			ID: "vmess-tcp-http", Protocol: domain.ProtocolVMess, Server: "5.5.5.5", Port: 80,
			UUID: "550e8400-e29b-41d4-a716-446655440005", Host: "fake.example.com", Path: "/index", Type: "tcp",
			ExtraParams: map[string]string{"headerType": "http", "scy": "aes-128-gcm", "aid": "0"},
		},
		{
			ID: "trojan-tls", Protocol: domain.ProtocolTrojan, Server: "6.6.6.6", Port: 443,
			UUID: "trojan-pass", Security: "tls", SNI: "trojan.example.com", Type: "tcp",
		},
		{
			ID: "ss-aead", Protocol: domain.ProtocolShadowsocks, Server: "7.7.7.7", Port: 8388,
			UUID: "ss-password", ExtraParams: map[string]string{"method": "aes-256-gcm"},
		},
		{
			ID: "socks5-auth", Protocol: domain.ProtocolSocks5, Server: "8.8.8.8", Port: 1080,
			UUID: "spass", ExtraParams: map[string]string{"username": "suser"},
		},
		{
			ID: "http-auth", Protocol: domain.ProtocolHTTP, Server: "9.9.9.9", Port: 8080,
			UUID: "hpass", ExtraParams: map[string]string{"username": "huser"},
		},
	}

	ports := make([]int, len(configs))
	for i := range configs {
		ports[i] = 31000 + i
	}

	rawCfg, instances := xe.buildPoolConfig(configs, ports)
	if len(instances) != len(configs) {
		t.Fatalf("expected %d instances, got %d", len(configs), len(instances))
	}

	data, err := json.MarshalIndent(rawCfg, "", "  ")
	if err != nil {
		t.Fatalf("failed to marshal xray config: %v", err)
	}

	// Verify key structural fields exist (and deprecated allowInsecure is NOT emitted for Xray 26+)
	cfgStr := string(data)
	for _, needle := range []string{`"protocol": "http"`, `"httpupgradeSettings"`, `"xhttpSettings"`, `"tcpSettings"`, `"multiMode": true`, `"suser"`, `"huser"`} {
		if !strings.Contains(cfgStr, needle) {
			t.Errorf("expected generated xray config to contain %s", needle)
		}
	}
	if strings.Contains(cfgStr, `"allowInsecure"`) {
		t.Errorf("generated xray config must not emit removed allowInsecure field")
	}

	// If local bin/xray.exe exists, validate the generated JSON against the real Xray core!
	xrayBin := filepath.Join("..", "..", "bin", XrayBinaryName())
	if _, statErr := os.Stat(xrayBin); statErr == nil {
		tmpFile, err := os.CreateTemp("", "cips_xray_validate_*.json")
		if err != nil {
			t.Fatalf("temp file error: %v", err)
		}
		defer os.Remove(tmpFile.Name())
		_, _ = tmpFile.Write(data)
		_ = tmpFile.Close()

		cmd := exec.Command(xrayBin, "run", "-test", "-c", tmpFile.Name())
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("real xray binary rejected generated pool config: %v\nOutput:\n%s", err, string(out))
		}
	}
}

func TestRollingLogBufferPortScopingAndClear(t *testing.T) {
	buf := NewRollingLogBuffer(50)
	_, _ = buf.Write([]byte("2026/12/25 [Warning] inbound_20005 reality invalid public key\n"))
	_, _ = buf.Write([]byte("2026/12/25 [Warning] inbound_20006 failed to dial upstream: connection refused\n"))

	logs20006 := buf.GetLogsForPort(20006, 5)
	if len(logs20006) != 1 || strings.Contains(logs20006[0], "reality") {
		t.Fatalf("expected port 20006 logs to be isolated from port 20005 reality error, got: %v", logs20006)
	}

	buf.Clear()
	if len(buf.Lines()) != 0 {
		t.Fatalf("expected buffer empty after Clear()")
	}
}
