package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/model"
)

// Finding is one doctor check result.
type Finding struct {
	ID       string `json:"id"`
	Severity string `json:"severity"` // error | warning
	Message  string `json:"message"`
	Pointer  string `json:"pointer,omitempty"`
	Path     string `json:"path,omitempty"`
}

// DoctorReport is the --json output shape.
type DoctorReport struct {
	OK       bool      `json:"ok"`
	Project  string    `json:"project"`
	Findings []Finding `json:"findings"`
}

// doctorRun executes `peekaboo doctor` and returns its exit code:
// 0 clean, 1 findings, 2 tool error.
func doctorRun(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	project := fs.String("project", "", "game project directory containing peekaboo.json")
	serviceURL := fs.String("service-url", "", "optional admin base URL to check /healthz")
	keyFile := fs.String("key", "", "optional auth key file to check")
	asJSON := fs.Bool("json", false, "emit JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *project == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: peekaboo doctor --project DIR [--key FILE] [--service-url URL] [--json]")
		return 2
	}
	info, err := os.Stat(*project)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo doctor: %v\n", err)
		return 2
	}
	if !info.IsDir() {
		fmt.Fprintf(stderr, "peekaboo doctor: %s is not a directory\n", *project)
		return 2
	}

	findings := []Finding{}
	add := func(f Finding) { findings = append(findings, f) }

	// PB001/PB002: manifest presence and validity.
	manifestPath := filepath.Join(*project, "peekaboo.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			add(Finding{ID: "PB001", Severity: "error", Message: "peekaboo.json is missing", Path: "peekaboo.json"})
		} else {
			add(Finding{ID: "PB001", Severity: "error", Message: fmt.Sprintf("peekaboo.json cannot be read: %v", err), Path: "peekaboo.json"})
		}
	} else if m, err := manifest.Parse(raw); err != nil {
		var ve *manifest.ValidationError
		if errors.As(err, &ve) {
			msg := fmt.Sprintf("invalid manifest at %s", pointerOrRoot(ve.Path))
			if ve.Msg != "" {
				msg += ": " + ve.Msg
			}
			add(Finding{ID: "PB002", Severity: "error", Message: msg, Pointer: ve.Path, Path: "peekaboo.json"})
		} else {
			add(Finding{ID: "PB002", Severity: "error", Message: "invalid manifest: " + err.Error(), Path: "peekaboo.json"})
		}
	} else {
		// Derived checks that do not duplicate manifest validation.
		if len(m.Reports) > 0 {
			add(Finding{ID: "PB010", Severity: "warning", Message: "reports is reserved and ignored in v1", Pointer: "reports", Path: "peekaboo.json"})
		}
	}

	// PB003: optional key file readable and well-formed.
	if strings.TrimSpace(*keyFile) != "" {
		keyRaw, err := os.ReadFile(*keyFile)
		if err != nil {
			add(Finding{ID: "PB003", Severity: "error", Message: fmt.Sprintf("key file is not readable: %v", err), Path: *keyFile})
		} else if _, _, err := model.DecodeAuthKey(keyRaw); err != nil {
			add(Finding{ID: "PB003", Severity: "error", Message: "invalid key file: " + err.Error(), Path: *keyFile})
		}
	}

	// PB004: optional service reachability.
	if strings.TrimSpace(*serviceURL) != "" {
		base := strings.TrimRight(strings.TrimSpace(*serviceURL), "/")
		url := base + "/healthz"
		client := &http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get(url)
		if err != nil {
			add(Finding{ID: "PB004", Severity: "error", Message: fmt.Sprintf("service is not reachable at %s: %v", url, err)})
		} else {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				add(Finding{ID: "PB004", Severity: "error", Message: fmt.Sprintf("service health check returned HTTP %d at %s", resp.StatusCode, url)})
			}
		}
	}

	report := DoctorReport{
		OK:       len(findings) == 0,
		Project:  *project,
		Findings: findings,
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
	} else {
		for _, f := range findings {
			loc := f.Path
			if f.Pointer != "" {
				loc = strings.TrimSpace(f.Path + " " + f.Pointer)
			}
			if loc != "" {
				fmt.Fprintf(stdout, "%s %s %s: %s\n", f.Severity, f.ID, loc, f.Message)
			} else {
				fmt.Fprintf(stdout, "%s %s: %s\n", f.Severity, f.ID, f.Message)
			}
		}
		if len(findings) == 0 {
			fmt.Fprintln(stdout, "ok: no findings")
		}
	}
	if len(findings) > 0 {
		return 1
	}
	return 0
}

func pointerOrRoot(p string) string {
	if strings.TrimSpace(p) == "" {
		return "/"
	}
	return p
}
