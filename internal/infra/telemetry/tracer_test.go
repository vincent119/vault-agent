package telemetry

import (
	"context"
	"encoding/base64"
	"testing"

	"vault-agent/internal/configs"
)

func TestParseOTLPHeaders(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want map[string]string
	}{
		{name: "empty", raw: "", want: nil},
		{name: "whitespace", raw: "  ", want: nil},
		{name: "valid pairs", raw: "tenant=team-a, token = value ", want: map[string]string{"tenant": "team-a", "token": "value"}},
		{name: "value contains equals", raw: "authorization=token=part", want: map[string]string{"authorization": "token=part"}},
		{name: "ignores invalid entries", raw: "invalid,=missing-key, valid=value, ,key=", want: map[string]string{"valid": "value", "key": ""}},
		{name: "only invalid entries", raw: "invalid,=missing-key", want: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseOTLPHeaders(tt.raw)
			if len(got) != len(tt.want) {
				t.Fatalf("parseOTLPHeaders() length = %d, want %d", len(got), len(tt.want))
			}
			for key, wantValue := range tt.want {
				if got[key] != wantValue {
					t.Fatalf("parseOTLPHeaders()[%q] = %q, want %q", key, got[key], wantValue)
				}
			}
		})
	}
}

func TestBuildOTLPHeaders(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString([]byte("user:password"))
	tests := []struct {
		name      string
		headers   string
		basicAuth string
		want      map[string]string
	}{
		{name: "empty", want: nil},
		{name: "headers only", headers: "tenant=team-a", want: map[string]string{"tenant": "team-a"}},
		{name: "basic auth only", basicAuth: " user:password ", want: map[string]string{"Authorization": "Basic " + encoded}},
		{
			name:      "basic auth overrides authorization header",
			headers:   "Authorization=Bearer old,tenant=team-a",
			basicAuth: "user:password",
			want:      map[string]string{"Authorization": "Basic " + encoded, "tenant": "team-a"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildOTLPHeaders(tt.headers, tt.basicAuth)
			if len(got) != len(tt.want) {
				t.Fatalf("buildOTLPHeaders() length = %d, want %d", len(got), len(tt.want))
			}
			for key, wantValue := range tt.want {
				if got[key] != wantValue {
					t.Fatalf("buildOTLPHeaders()[%q] = %q, want %q", key, got[key], wantValue)
				}
			}
		})
	}
}

func TestInitTracer_SupportedExporters(t *testing.T) {
	tests := []struct {
		name string
		cfg  *configs.TelemetryConfig
	}{
		{name: "nil config uses stdout"},
		{name: "empty endpoint uses stdout", cfg: &configs.TelemetryConfig{}},
		{
			name: "http exporter with gzip and headers",
			cfg: &configs.TelemetryConfig{
				OTLPEndpoint:    "127.0.0.1:4318",
				OTLPTransport:   " HTTP ",
				OTLPCompression: " GZIP ",
				OTLPHeaders:     "tenant=team-a",
				OTLPBasicAuth:   "user:password",
			},
		},
		{
			name: "grpc exporter is default",
			cfg: &configs.TelemetryConfig{
				OTLPEndpoint:    "127.0.0.1:4317",
				OTLPCompression: "gzip",
				OTLPHeaders:     "tenant=team-a",
			},
		},
		{
			name: "explicit grpc exporter without optional settings",
			cfg: &configs.TelemetryConfig{
				OTLPEndpoint:  "127.0.0.1:4317",
				OTLPTransport: "grpc",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shutdown, err := InitTracer(context.Background(), "vault-agent-test", tt.cfg)
			if err != nil {
				t.Fatalf("InitTracer() error = %v", err)
			}
			if shutdown == nil {
				t.Fatal("InitTracer() shutdown = nil")
			}
			if err := shutdown(context.Background()); err != nil {
				t.Fatalf("tracer shutdown error = %v", err)
			}
		})
	}
}
