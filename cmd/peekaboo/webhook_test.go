package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeWebhookConfig(t *testing.T, webhookURL string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "peekaboo.toml")
	body := "dev = true\n[alerts]\nwebhook_url = \"" + webhookURL + "\"\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAlertsTestWebhookSuccessJSON(t *testing.T) {
	var gotBody map[string]any
	var gotCT string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCT = r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &gotBody); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	cfg := writeWebhookConfig(t, srv.URL+"/hook")
	var out, errBuf bytes.Buffer
	code := alertsCmd(context.Background(), []string{"test-webhook", "--config", cfg, "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %q", code, errBuf.String())
	}
	var result struct {
		Sent   bool `json:"sent"`
		Status int  `json:"status"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || !result.Sent || result.Status != 200 {
		t.Fatalf("output = %q (err %v)", out.String(), err)
	}
	if gotCT != "application/json" {
		t.Fatalf("Content-Type = %q", gotCT)
	}
	if len(gotBody) != 7 || gotBody["schema"] != float64(1) || gotBody["kind"] != "test" ||
		gotBody["state"] != "test" || gotBody["game_id"] != "" || gotBody["server_id"] != "" ||
		gotBody["severity"] != "" || gotBody["at"] == float64(0) {
		t.Fatalf("test webhook body = %v", gotBody)
	}
	if errBuf.Len() != 0 {
		t.Fatalf("unexpected stderr: %q", errBuf.String())
	}
}

func TestAlertsTestWebhookFailureAndSecrecy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	cfg := writeWebhookConfig(t, srv.URL+"/hook/SECRET_PATH?token=QUERY_SECRET")
	var out, errBuf bytes.Buffer
	code := alertsCmd(context.Background(), []string{"test-webhook", "--config", cfg}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("non-2xx exit = %d, want 1", code)
	}
	if strings.Contains(errBuf.String(), "SECRET") || strings.Contains(errBuf.String(), srv.URL) {
		t.Fatalf("stderr leaked URL: %q", errBuf.String())
	}

	// Connection failure with JSON output must not leak the URL either.
	srv.Close()
	out.Reset()
	errBuf.Reset()
	code = alertsCmd(context.Background(), []string{"test-webhook", "--config", cfg, "--json"}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("connection failure exit = %d, want 1", code)
	}
	var result testWebhookResult
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatalf("json output = %q: %v", out.String(), err)
	}
	if result.Sent || result.Error == "" {
		t.Fatalf("json failure result = %+v", result)
	}
	combined := out.String() + errBuf.String()
	if strings.Contains(combined, "SECRET") || strings.Contains(combined, srv.URL) {
		t.Fatalf("output leaked URL: %q", combined)
	}
}

func TestAlertsTestWebhookConfigErrors(t *testing.T) {
	// No webhook configured.
	cfgNoHook := filepath.Join(t.TempDir(), "peekaboo.toml")
	if err := os.WriteFile(cfgNoHook, []byte("dev = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if code := alertsCmd(context.Background(), []string{"test-webhook", "--config", cfgNoHook}, &out, &errBuf); code != 1 {
		t.Fatalf("unconfigured exit = %d, want 1", code)
	}
	if !strings.Contains(errBuf.String(), "not configured") {
		t.Fatalf("unconfigured stderr = %q", errBuf.String())
	}

	// Both fields set is a config error.
	cfgBoth := filepath.Join(t.TempDir(), "peekaboo.toml")
	if err := os.WriteFile(cfgBoth, []byte("dev = true\n[alerts]\nwebhook_url = \"https://example.com/hook\"\nwebhook_url_file = \"/tmp/x\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := alertsCmd(context.Background(), []string{"test-webhook", "--config", cfgBoth}, &out, &errBuf); code != 1 {
		t.Fatalf("both set exit = %d, want 1", code)
	}

	// Wrong usage and unknown subcommand exit 2.
	out.Reset()
	errBuf.Reset()
	if code := alertsCmd(context.Background(), []string{"nope"}, &out, &errBuf); code != 2 {
		t.Fatalf("unknown subcommand exit = %d, want 2", code)
	}
	out.Reset()
	errBuf.Reset()
	if code := alertsCmd(context.Background(), []string{"test-webhook", "extra"}, &out, &errBuf); code != 2 {
		t.Fatalf("extra arg exit = %d, want 2", code)
	}
}
