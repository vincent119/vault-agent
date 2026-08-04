package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type failingWriter struct {
	err error
}

func (w failingWriter) Write([]byte) (int, error) {
	return 0, w.err
}

const validPolicyYAML = `version: v1
webhook_rules:
  - id: application
    namespaces: [team-a]
    service_accounts: [app]
    resources:
      - backend: vault
        path_prefixes: [teams/team-a/]
sync_rules: []
`

func writePolicyFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunCLI_ValidatePolicyFileSuccess(t *testing.T) {
	file := writePolicyFile(t, t.TempDir(), "valid.yaml", validPolicyYAML)
	var stdout, stderr bytes.Buffer

	code := runCLI([]string{"policy", "validate", "--file", file}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr = %q", code, stderr.String())
	}
	if stdout.String() != "policy validation succeeded\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestRunCLI_ValidatePolicyDirectorySuccess(t *testing.T) {
	dir := t.TempDir()
	writePolicyFile(t, dir, "10-webhook.yaml", validPolicyYAML)
	writePolicyFile(t, dir, "20-sync.yml", `version: v1
webhook_rules: []
sync_rules:
  - id: sync
    namespaces: [team-a]
    resources:
      - backend: aws
        path_prefixes: [teams/team-a/]
`)
	var stdout, stderr bytes.Buffer

	code := runCLI([]string{"policy", "validate", "--dir", dir}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr = %q", code, stderr.String())
	}
	if stdout.String() != "policy validation succeeded\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestRunCLI_InvalidPolicyReportsLocationWithoutSensitiveValues(t *testing.T) {
	const sensitiveMarker = "customer-production-secret-path"
	file := writePolicyFile(t, t.TempDir(), "invalid.yaml", `version: v1
webhook_rules:
  - id: invalid
    namespaces: [team-a]
    service_accounts: [app]
    resources:
      - backend: unsupported
        path_prefixes: [`+sensitiveMarker+`]
`)
	var stdout, stderr bytes.Buffer

	code := runCLI([]string{"policy", "validate", "--file", file}, &stdout, &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	for _, want := range []string{"invalid.yaml", "webhook_rules[0]", "invalid backend"} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("stderr = %q, want substring %q", stderr.String(), want)
		}
	}
	if strings.Contains(stderr.String(), sensitiveMarker) {
		t.Fatalf("stderr must not contain sensitive policy value: %q", stderr.String())
	}
}

func TestRunCLI_UsageErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "missing source", args: []string{"policy", "validate"}},
		{name: "conflicting sources", args: []string{"policy", "validate", "--file", "a.yaml", "--dir", "policies"}},
		{name: "unknown command", args: []string{"policy", "unknown"}},
		{name: "unexpected positional argument", args: []string{"policy", "validate", "policy.yaml"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runCLI(tt.args, &stdout, &stderr)
			if code != 2 {
				t.Fatalf("exit code = %d, want 2", code)
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
			if !strings.Contains(stderr.String(), "Usage: vault-agent policy validate") {
				t.Fatalf("stderr = %q, want usage", stderr.String())
			}
		})
	}
}

func TestRunCLI_ValidatePolicySuccessWriterFailure(t *testing.T) {
	file := writePolicyFile(t, t.TempDir(), "valid.yaml", validPolicyYAML)
	wantErr := errors.New("stdout unavailable")
	var stderr bytes.Buffer

	code := runCLI([]string{"policy", "validate", "--file", file}, failingWriter{err: wantErr}, &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "write policy validation result failed") {
		t.Fatalf("stderr = %q, want safe write failure message", stderr.String())
	}
	if strings.Contains(stderr.String(), file) {
		t.Fatalf("stderr must not contain policy path: %q", stderr.String())
	}
}

func TestRunCLI_ErrorWriterFailurePreservesExitCode(t *testing.T) {
	invalidPolicy := writePolicyFile(t, t.TempDir(), "invalid.yaml", `version: v1
webhook_rules:
  - id: invalid
    namespaces: [team-a]
    service_accounts: [app]
    resources:
      - backend: unsupported
        path_prefixes: [sensitive-path]
sync_rules: []
`)
	wantErr := errors.New("stderr unavailable")

	tests := []struct {
		name string
		args []string
		want int
	}{
		{name: "usage", args: []string{"policy", "unknown"}, want: 2},
		{name: "validation", args: []string{"policy", "validate", "--file", invalidPolicy}, want: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout bytes.Buffer
			code := runCLI(tt.args, &stdout, failingWriter{err: wantErr})
			if code != tt.want {
				t.Fatalf("exit code = %d, want %d", code, tt.want)
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}
