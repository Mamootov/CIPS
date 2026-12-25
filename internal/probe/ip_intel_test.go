package probe

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestQueryIPAPIIncludesLatLonAndHosting(t *testing.T) {
	if !strings.Contains(ipAPIURL, "lat,lon") {
		t.Fatalf("ipAPIURL must request lat,lon fields, got %s", ipAPIURL)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","country":"Germany","countryCode":"DE","city":"Frankfurt","isp":"Hetzner Online GmbH","org":"Hetzner","as":"AS24940 Hetzner","query":"185.120.45.10","hosting":true,"lat":50.1109,"lon":8.6821}`))
	}))
	defer srv.Close()

	orig := ipAPIURL
	ipAPIURL = srv.URL
	defer func() { ipAPIURL = orig }()

	client, err := BuildTLSClient("", 3e9)
	if err != nil {
		t.Fatalf("BuildTLSClient error: %v", err)
	}

	info, err := queryIPAPI(context.Background(), client)
	if err != nil || !info.Success {
		t.Fatalf("queryIPAPI failed: err=%v info=%+v", err, info)
	}
	if info.ConnectionType != "Data Center" || info.CountryCode != "DE" || info.Latitude != 50.1109 || info.Longitude != 8.6821 {
		t.Errorf("unexpected ip-api enrichment: %+v", info)
	}
}

func TestQueryIPWhoIsResidential(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"ip":"95.82.12.4","country":"United States","country_code":"US","city":"Dallas","latitude":32.7767,"longitude":-96.797,"connection":{"asn":7018,"org":"AT&T Services","isp":"AT&T Internet","type":"Residential"}}`))
	}))
	defer srv.Close()

	orig := ipWhoIsURL
	ipWhoIsURL = srv.URL
	defer func() { ipWhoIsURL = orig }()

	client, err := BuildTLSClient("", 3e9)
	if err != nil {
		t.Fatalf("BuildTLSClient error: %v", err)
	}

	info, err := queryIPWhoIs(context.Background(), client)
	if err != nil || !info.Success {
		t.Fatalf("queryIPWhoIs failed: err=%v info=%+v", err, info)
	}
	if info.ConnectionType != "Residential" || info.ASN != "AS7018" || info.City != "Dallas" {
		t.Errorf("unexpected ipwho.is enrichment: %+v", info)
	}
}

func TestQueryCloudflareTrace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("fl=52f10\nh=speed.cloudflare.com\nip=185.209.196.174\nts=1700000000\nloc=DE\n"))
	}))
	defer srv.Close()

	orig := cloudflareTraceURL
	cloudflareTraceURL = srv.URL
	defer func() { cloudflareTraceURL = orig }()

	client, err := BuildTLSClient("", 3e9)
	if err != nil {
		t.Fatalf("BuildTLSClient error: %v", err)
	}

	info, err := queryCloudflareTrace(context.Background(), client)
	if err != nil || !info.Success {
		t.Fatalf("queryCloudflareTrace failed: err=%v info=%+v", err, info)
	}
	if info.ExitIP != "185.209.196.174" || info.CountryCode != "DE" {
		t.Errorf("unexpected cloudflare trace enrichment: %+v", info)
	}
}
