package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/ammunoz/peekaboo/internal/alerts"
)

const alertsUsage = "usage: peekaboo alerts test-webhook [--config PATH] [--json]"

func alertsCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "test-webhook" {
		fmt.Fprintln(stderr, alertsUsage)
		return 2
	}
	return alertsTestWebhookCmd(ctx, args[1:], stdout, stderr)
}

type testWebhookResult struct {
	Sent   bool   `json:"sent"`
	Status int    `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

func alertsTestWebhookCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("alerts test-webhook", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "peekaboo.toml path")
	jsonOut := fs.Bool("json", false, "print JSON result")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, alertsUsage)
		return 2
	}
	fail := func(msg string) int {
		if *jsonOut {
			if err := printJSON(stdout, testWebhookResult{Sent: false, Error: msg}); err != nil {
				fmt.Fprintf(stderr, "peekaboo alerts test-webhook: %v\n", err)
			}
		} else {
			fmt.Fprintf(stderr, "peekaboo alerts test-webhook: %s\n", msg)
		}
		return 1
	}

	cfg, err := loadCLIConfig(*configPath)
	if err != nil {
		return fail(err.Error())
	}
	rawURL, err := cfg.Alerts.ResolveWebhookURL()
	if err != nil {
		return fail(err.Error())
	}
	if rawURL == "" {
		return fail("alert webhook is not configured")
	}
	if err := alerts.ValidateWebhookURL(rawURL, cfg.Dev); err != nil {
		return fail(err.Error())
	}
	payload := alerts.TestWebhookPayload(time.Now())
	status, err := alerts.SendWebhook(ctx, &http.Client{}, rawURL, payload, alerts.DefaultWebhookTimeout)
	if err != nil {
		return fail(err.Error())
	}
	if *jsonOut {
		if err := printJSON(stdout, testWebhookResult{Sent: true, Status: status}); err != nil {
			fmt.Fprintf(stderr, "peekaboo alerts test-webhook: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprintf(stdout, "webhook accepted: HTTP %d\n", status)
	return 0
}
