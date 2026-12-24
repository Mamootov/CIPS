package probe

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cips/internal/domain"
	"cips/internal/engine"
)

func TestCustomProbeRequiredBodyAndStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"service":"deepseek","status":"ready"}`))
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`blocked`))
	}))
	defer srv.Close()

	pPass := NewCustomProbe(domain.ProbeDefinition{
		ID:             "deepseek",
		Name:           "DeepSeek",
		TargetURL:      srv.URL + "/ok",
		Method:         "GET",
		ExpectedStatus: 200,
		RequiredBody:   `"status":"ready"`,
		TimeoutMs:      3000,
	})
	res := pPass.Evaluate(context.Background(), "")
	if res.Status != domain.StatusPass {
		t.Fatalf("expected custom probe with RequiredBody to PASS (regression for closed body bug), got %+v", res)
	}
	if res.Diagnostic == nil {
		t.Errorf("expected Diagnostic populated on custom probe PASS")
	}

	pFailBody := NewCustomProbe(domain.ProbeDefinition{
		ID:             "deepseek_miss",
		Name:           "DeepSeek Miss",
		TargetURL:      srv.URL + "/ok",
		Method:         "GET",
		ExpectedStatus: 200,
		RequiredBody:   `NON_EXISTENT_TOKEN`,
		TimeoutMs:      3000,
	})
	resMiss := pFailBody.Evaluate(context.Background(), "")
	if resMiss.Status != domain.StatusFail || !strings.Contains(resMiss.ErrorMessage, "assertion failed") {
		t.Fatalf("expected body assertion fail, got %+v", resMiss)
	}

	pFailStatus := NewCustomProbe(domain.ProbeDefinition{
		ID:             "deepseek_403",
		Name:           "DeepSeek 403",
		TargetURL:      srv.URL + "/denied",
		Method:         "GET",
		ExpectedStatus: 200,
		TimeoutMs:      3000,
	})
	res403 := pFailStatus.Evaluate(context.Background(), "")
	if res403.Status != domain.StatusFail || res403.HTTPCode != 403 || res403.Diagnostic == nil {
		t.Fatalf("expected status 403 failure with diagnostic, got %+v", res403)
	}
}

func TestInspectResponsePortScopedLogsAndWrappedInterceptURL(t *testing.T) {
	engine.GlobalEngineLog.Clear()
	defer engine.GlobalEngineLog.Clear()
	_, _ = engine.GlobalEngineLog.Write([]byte("2026/12/25 [Warning] inbound_21001 reality invalid public key\n"))
	_, _ = engine.GlobalEngineLog.Write([]byte("2026/12/25 [Warning] inbound_21002 failed to dial: connection refused\n"))

	// Port 21002 must NOT be misclassified as BAD_REALITY_KEY from port 21001
	err2 := errors.New("dial tcp 127.0.0.1:21002: connectex: actively refused it")
	diag2 := InspectResponse(nil, nil, err2, "https://gemini.google.com/")
	if diag2.InterceptionType != domain.InterceptUpstreamRefused {
		t.Errorf("expected UPSTREAM_REFUSED for port 21002, got %s (log=%q)", diag2.InterceptionType, diag2.EngineLog)
	}

	// Port 21099 (with no matching lines) must ALSO NOT inherit port 21001's scoped reality error!
	err3 := errors.New("dial tcp 127.0.0.1:21099: connectex: actively refused it")
	diag3 := InspectResponse(nil, nil, err3, "https://gemini.google.com/")
	if diag3.InterceptionType != domain.InterceptLocalEngineError {
		t.Errorf("expected LOCAL_ENGINE_ERROR for unrelated port 21099, got %s (log=%q)", diag3.InterceptionType, diag3.EngineLog)
	}

	// Wrapped redirect error must extract clean URL
	wrapped := errors.New(`Get "https://aistudio.google.com/": GOOGLE_REGION_BLOCKED_INTERCEPT:https://ai.google.dev/gemini-api/docs/available-regions`)
	diagGeo := InspectResponse(nil, nil, wrapped, "https://aistudio.google.com/")
	if diagGeo.FinalURL != "https://ai.google.dev/gemini-api/docs/available-regions" {
		t.Errorf("expected clean extracted FinalURL, got %q", diagGeo.FinalURL)
	}
}
