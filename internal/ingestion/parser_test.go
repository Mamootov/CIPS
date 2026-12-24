package ingestion

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"cips/internal/domain"
)

func TestParseVLESS(t *testing.T) {
	raw := "vless://550e8400-e29b-41d4-a716-446655440000@194.87.21.45:443?security=reality&sni=yahoo.com&fp=chrome&pbk=testpubkey&sid=testsid&type=tcp#MyNode"
	cfg, err := ParseURI(raw)
	if err != nil {
		t.Fatalf("unexpected error parsing vless: %v", err)
	}

	if cfg.Protocol != domain.ProtocolVLESS {
		t.Errorf("expected protocol vless, got %s", cfg.Protocol)
	}
	if cfg.Server != "194.87.21.45" {
		t.Errorf("expected server 194.87.21.45, got %s", cfg.Server)
	}
	if cfg.Port != 443 {
		t.Errorf("expected port 443, got %d", cfg.Port)
	}
	if cfg.UUID != "550e8400-e29b-41d4-a716-446655440000" {
		t.Errorf("expected uuid, got %s", cfg.UUID)
	}
	if cfg.Security != "reality" {
		t.Errorf("expected security reality, got %s", cfg.Security)
	}
	if cfg.SNI != "yahoo.com" {
		t.Errorf("expected sni yahoo.com, got %s", cfg.SNI)
	}
	if cfg.Remark != "MyNode" {
		t.Errorf("expected remark MyNode, got %s", cfg.Remark)
	}
}

func TestParseVMess(t *testing.T) {
	vmessData := map[string]interface{}{
		"v":    "2",
		"ps":   "TestVMess",
		"add":  "185.200.10.5",
		"port": "8080",
		"id":   "b831381d-6324-4d53-ad4f-8cda48b30811",
		"aid":  0,
		"net":  "ws",
		"type": "none",
		"host": "cloudflare.com",
		"path": "/graphql",
		"tls":  "tls",
	}
	b, _ := json.Marshal(vmessData)
	raw := "vmess://" + base64.StdEncoding.EncodeToString(b)

	cfg, err := ParseURI(raw)
	if err != nil {
		t.Fatalf("unexpected error parsing vmess: %v", err)
	}

	if cfg.Protocol != domain.ProtocolVMess {
		t.Errorf("expected protocol vmess, got %s", cfg.Protocol)
	}
	if cfg.Server != "185.200.10.5" {
		t.Errorf("expected server 185.200.10.5, got %s", cfg.Server)
	}
	if cfg.Port != 8080 {
		t.Errorf("expected port 8080, got %d", cfg.Port)
	}
	if cfg.Type != "ws" {
		t.Errorf("expected ws, got %s", cfg.Type)
	}
	if cfg.Path != "/graphql" {
		t.Errorf("expected path /graphql, got %s", cfg.Path)
	}
	if cfg.Remark != "TestVMess" {
		t.Errorf("expected remark TestVMess, got %s", cfg.Remark)
	}
}

func TestParseTrojan(t *testing.T) {
	raw := "trojan://secretpass@my.trojan.server:443?security=tls&sni=google.com#TrojanRemark"
	cfg, err := ParseURI(raw)
	if err != nil {
		t.Fatalf("unexpected error parsing trojan: %v", err)
	}

	if cfg.Protocol != domain.ProtocolTrojan {
		t.Errorf("expected trojan, got %s", cfg.Protocol)
	}
	if cfg.UUID != "secretpass" {
		t.Errorf("expected secretpass, got %s", cfg.UUID)
	}
	if cfg.Server != "my.trojan.server" {
		t.Errorf("expected my.trojan.server, got %s", cfg.Server)
	}
	if cfg.SNI != "google.com" {
		t.Errorf("expected google.com, got %s", cfg.SNI)
	}
}

func TestParseShadowsocks(t *testing.T) {
	userinfo := base64.URLEncoding.EncodeToString([]byte("aes-256-gcm:mysecretpassword"))
	raw := "ss://" + userinfo + "@1.2.3.4:8388#SSNode"
	cfg, err := ParseURI(raw)
	if err != nil {
		t.Fatalf("unexpected error parsing ss: %v", err)
	}

	if cfg.Protocol != domain.ProtocolShadowsocks {
		t.Errorf("expected shadowsocks, got %s", cfg.Protocol)
	}
	if cfg.Server != "1.2.3.4" {
		t.Errorf("expected server 1.2.3.4, got %s", cfg.Server)
	}
	if cfg.Port != 8388 {
		t.Errorf("expected port 8388, got %d", cfg.Port)
	}
	if cfg.UUID != "mysecretpassword" {
		t.Errorf("expected password mysecretpassword, got %s", cfg.UUID)
	}
}

func TestParseShadowsocksFullBase64SpecialChars(t *testing.T) {
	inner := "aes-256-gcm:p@ss/w+rd=123@10.20.30.40:8388"
	raw := "ss://" + base64.StdEncoding.EncodeToString([]byte(inner)) + "#SpecialSS"
	cfg, err := ParseURI(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server != "10.20.30.40" || cfg.Port != 8388 {
		t.Errorf("unexpected endpoint %s:%d", cfg.Server, cfg.Port)
	}
	if cfg.ExtraParams["method"] != "aes-256-gcm" {
		t.Errorf("unexpected method %q", cfg.ExtraParams["method"])
	}
	if cfg.UUID != "p@ss/w+rd=123" {
		t.Errorf("expected special password preserved, got %q", cfg.UUID)
	}
	if cfg.RawURI != raw {
		t.Errorf("expected original RawURI preserved")
	}
}

func TestExtractAndDeduplicateIgnoresWebLinksAndDistinguishesParams(t *testing.T) {
	raw := `
# Telegram channel: https://t.me/free_v2ray
https://github.com/barry-far/v2ray-config
https://t.me/somechannel/123
vless://11111111-1111-1111-1111-111111111111@104.16.1.1:443?security=tls&type=ws&host=a.example.com&path=/#CDN-A
vless://11111111-1111-1111-1111-111111111111@104.16.1.1:443?security=tls&type=ws&host=b.example.com&path=/#CDN-B
vless://22222222-2222-2222-2222-222222222222@1.2.3.4:443?security=reality&pbk=keyA&sid=01&type=grpc&serviceName=mygrpc#R1
vless://22222222-2222-2222-2222-222222222222@1.2.3.4:443?security=reality&pbk=keyB&sid=01&type=grpc&serviceName=mygrpc#R2
http://alice:secret@9.8.7.6:8080#ExplicitHTTP
socks5://bob:pass123@5.6.7.8:1080#AuthSocks
`
	cfgs, total := ExtractAndDeduplicate(raw)
	if total != 6 || len(cfgs) != 6 {
		t.Fatalf("expected 6 valid unique proxy configs (ignoring github/telegram links), got total=%d unique=%d", total, len(cfgs))
	}
	if cfgs[2].Path != "mygrpc" {
		t.Errorf("expected gRPC serviceName populated into Path, got %q", cfgs[2].Path)
	}
	if cfgs[4].Protocol != domain.ProtocolHTTP || cfgs[4].ExtraParams["username"] != "alice" || cfgs[4].UUID != "secret" {
		t.Errorf("unexpected HTTP proxy parse: %+v", cfgs[4])
	}
	if cfgs[5].Protocol != domain.ProtocolSocks5 || cfgs[5].ExtraParams["username"] != "bob" || cfgs[5].UUID != "pass123" {
		t.Errorf("unexpected SOCKS5 proxy parse: %+v", cfgs[5])
	}
}

func TestBuildSubscriptionCandidateURLs(t *testing.T) {
	u1 := BuildSubscriptionCandidateURLs("https://raw.githubusercontent.com/barry-far/V2ray-config/main/Splitted-By-Protocol/vless.txt")
	if len(u1) != 2 || u1[1] != "https://cdn.jsdelivr.net/gh/barry-far/V2ray-config@main/Splitted-By-Protocol/vless.txt" {
		t.Errorf("unexpected raw github candidates: %v", u1)
	}

	u2 := BuildSubscriptionCandidateURLs("https://raw.githubusercontent.com/0xRadikal/Free-v2ray-Configs/refs/heads/main/verified/configs.txt")
	if len(u2) != 2 || u2[1] != "https://cdn.jsdelivr.net/gh/0xRadikal/Free-v2ray-Configs@main/verified/configs.txt" {
		t.Errorf("unexpected refs/heads candidates: %v", u2)
	}

	u3 := BuildSubscriptionCandidateURLs("https://github.com/0xRadikal/Free-v2ray-Configs/blob/main/top100.txt")
	if len(u3) != 2 || u3[0] != "https://raw.githubusercontent.com/0xRadikal/Free-v2ray-Configs/main/top100.txt" || u3[1] != "https://cdn.jsdelivr.net/gh/0xRadikal/Free-v2ray-Configs@main/top100.txt" {
		t.Errorf("unexpected github blob candidates: %v", u3)
	}
}
