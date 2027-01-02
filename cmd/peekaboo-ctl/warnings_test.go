package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/release"
)

func (e *releaseEnv) setWarningsCommand(args ...string) {
	e.t.Helper()
	configPath := filepath.Join(e.configDir, "minimal-game.prod-1.toml")
	raw, err := os.ReadFile(configPath)
	if err != nil {
		e.t.Fatal(err)
	}
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = fmt.Sprintf("%q", a)
	}
	text := string(raw)
	if !strings.Contains(text, "\n[game]\n") {
		e.t.Fatalf("config missing [game]: %s", text)
	}
	text = strings.Replace(text, "\n[game]\n", "\nwarnings_command = ["+strings.Join(quoted, ", ")+"]\n\n[game]\n", 1)
	if err := os.WriteFile(configPath, []byte(text), 0o644); err != nil {
		e.t.Fatal(err)
	}
	cfg, err := release.ParseConfig([]byte(text))
	if err != nil {
		e.t.Fatalf("ParseConfig with warnings_command: %v", err)
	}
	e.cfg = cfg
	if err := os.MkdirAll(cfg.Compose.Directory, 0o755); err != nil {
		e.t.Fatal(err)
	}
}

func writeTestScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "warnings.sh")
	if err := os.WriteFile(path, []byte("#!/usr/bin/env bash\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func packWithRequires(t *testing.T, requires *release.Requires) []byte {
	t.Helper()
	serverDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(serverDir, "game"), []byte("server-body"), 0o755); err != nil {
		t.Fatal(err)
	}
	webDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte("<h1>web</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := release.Pack(release.PackOptions{
		ServerDir: serverDir, WebDir: webDir, Commit: "abcdef1234567",
		Requires: requires, Out: &buf,
	}); err != nil {
		t.Fatalf("Pack: %v", err)
	}
	return buf.Bytes()
}

func warningCodes(warnings []release.Warning) []string {
	var out []string
	for _, w := range warnings {
		out = append(out, w.Code)
	}
	return out
}

func TestReleaseStageWarnings(t *testing.T) {
	requires := &release.Requires{
		AddonVersion: "0.4.0",
		Forms:        []release.RequireForm{{ID: "post_match", Version: 1}},
	}
	cases := []struct {
		name     string
		response string
		want     []string
	}{
		{
			"newer version all present",
			`{"service_version":"0.5.0","forms":[{"id":"post_match","version":1}]}`,
			nil,
		},
		{
			"equal version all present",
			`{"service_version":"0.4.0","forms":[{"id":"post_match","version":1}]}`,
			nil,
		},
		{
			"older version",
			`{"service_version":"0.3.9","forms":[{"id":"post_match","version":1}]}`,
			[]string{release.WarningAddonVersionTooOld},
		},
		{
			"garbage version",
			`{"service_version":"dev","forms":[{"id":"post_match","version":1}]}`,
			[]string{release.WarningCouldNotCheckAddon},
		},
		{
			"missing form",
			`{"service_version":"0.4.0","forms":[{"id":"post_match","version":2}]}`,
			[]string{release.WarningFormNotRegistered},
		},
		{
			"missing and older",
			`{"service_version":"0.3.0","forms":[]}`,
			[]string{release.WarningAddonVersionTooOld, release.WarningFormNotRegistered},
		},
		{
			"missing forms field",
			`{"service_version":"0.4.0"}`,
			[]string{release.WarningCouldNotCheckForms},
		},
		{
			"null forms field",
			`{"service_version":"0.4.0","forms":null}`,
			[]string{release.WarningCouldNotCheckForms},
		},
		{
			"malformed json",
			`not json`,
			[]string{release.WarningCouldNotCheckAddon, release.WarningCouldNotCheckForms},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := setupReleaseEnv(t)
			script := writeTestScript(t, "printf '%s\\n' '"+tc.response+"'\n")
			env.setWarningsCommand(script)
			archive := packWithRequires(t, requires)
			code, out, errOut := runReleaseCmd(t, string(archive), "stage", "--game", "minimal-game", "--server", "prod-1", "--config-dir", env.configDir)
			if code != 0 || errOut != "" {
				t.Fatalf("stage = %d out=%s err=%s", code, out, errOut)
			}
			validateResultJSON(t, out)
			r := decodeResult(t, out)
			if r.Result != release.ResultStaged || r.Release == nil || r.Waiting == nil {
				t.Fatalf("result changed: %+v", r)
			}
			if got := warningCodes(r.Warnings); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("warning codes = %v, want %v (%+v)", got, tc.want, r.Warnings)
			}
			for _, w := range r.Warnings {
				if w.Message == "" {
					t.Errorf("warning %+v has empty message", w)
				}
			}
		})
	}
}

func TestReleaseStageWarningsCommandMissingFailingTimeout(t *testing.T) {
	requires := &release.Requires{
		AddonVersion: "0.4.0",
		Forms:        []release.RequireForm{{ID: "post_match", Version: 1}},
	}
	both := []string{release.WarningCouldNotCheckAddon, release.WarningCouldNotCheckForms}

	t.Run("no warnings_command", func(t *testing.T) {
		env := setupReleaseEnv(t)
		archive := packWithRequires(t, requires)
		code, out, errOut := runReleaseCmd(t, string(archive), "stage", "--game", "minimal-game", "--server", "prod-1", "--config-dir", env.configDir)
		if code != 0 || errOut != "" {
			t.Fatalf("stage = %d %s %s", code, out, errOut)
		}
		validateResultJSON(t, out)
		r := decodeResult(t, out)
		if r.Result != release.ResultStaged || !reflect.DeepEqual(warningCodes(r.Warnings), both) {
			t.Fatalf("result = %+v", r)
		}
	})

	t.Run("missing binary", func(t *testing.T) {
		env := setupReleaseEnv(t)
		env.setWarningsCommand(filepath.Join(t.TempDir(), "does-not-exist"))
		archive := packWithRequires(t, requires)
		code, out, errOut := runReleaseCmd(t, string(archive), "stage", "--game", "minimal-game", "--server", "prod-1", "--config-dir", env.configDir)
		if code != 0 || errOut != "" {
			t.Fatalf("stage = %d %s %s", code, out, errOut)
		}
		validateResultJSON(t, out)
		r := decodeResult(t, out)
		if r.Result != release.ResultStaged || !reflect.DeepEqual(warningCodes(r.Warnings), both) {
			t.Fatalf("result = %+v", r)
		}
	})

	t.Run("failing script", func(t *testing.T) {
		env := setupReleaseEnv(t)
		script := writeTestScript(t, "echo boom >&2\nexit 3\n")
		env.setWarningsCommand(script)
		archive := packWithRequires(t, requires)
		code, out, errOut := runReleaseCmd(t, string(archive), "stage", "--game", "minimal-game", "--server", "prod-1", "--config-dir", env.configDir)
		if code != 0 || errOut != "" {
			t.Fatalf("stage = %d %s %s", code, out, errOut)
		}
		validateResultJSON(t, out)
		r := decodeResult(t, out)
		if r.Result != release.ResultStaged || !reflect.DeepEqual(warningCodes(r.Warnings), both) {
			t.Fatalf("result = %+v", r)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		old := release.WarningsTimeout
		release.WarningsTimeout = 100 * time.Millisecond
		t.Cleanup(func() { release.WarningsTimeout = old })
		env := setupReleaseEnv(t)
		script := writeTestScript(t, "sleep 10\nprintf '%s\\n' '{\"service_version\":\"0.4.0\",\"forms\":[]}'\n")
		env.setWarningsCommand(script)
		archive := packWithRequires(t, requires)
		start := time.Now()
		code, out, errOut := runReleaseCmd(t, string(archive), "stage", "--game", "minimal-game", "--server", "prod-1", "--config-dir", env.configDir)
		elapsed := time.Since(start)
		if code != 0 || errOut != "" {
			t.Fatalf("stage = %d %s %s", code, out, errOut)
		}
		if elapsed > 3*time.Second {
			t.Fatalf("timeout warning took %v", elapsed)
		}
		validateResultJSON(t, out)
		r := decodeResult(t, out)
		if r.Result != release.ResultStaged || !reflect.DeepEqual(warningCodes(r.Warnings), both) {
			t.Fatalf("result = %+v (elapsed %v)", r, elapsed)
		}
	})
}

func TestReleaseStageWarningsOnlyWhenRequiresAndArgsAndDir(t *testing.T) {
	env := setupReleaseEnv(t)
	logPath := filepath.Join(t.TempDir(), "call.log")
	script := writeTestScript(t, fmt.Sprintf(`{ pwd; printf '%%s\n' "$@"; } > %q
printf '%%s\n' '{"service_version":"0.4.0","forms":[{"id":"post_match","version":1}]}'
`, logPath))
	env.setWarningsCommand(script)

	// Without requires the warnings command is not run and the result has no warnings.
	noRequires, _ := env.pack("abcdef1234567", "plain", "server", "<h1>web</h1>")
	code, out, errOut := runReleaseCmd(t, string(noRequires), "stage", "--game", "minimal-game", "--server", "prod-1", "--config-dir", env.configDir)
	if code != 0 || errOut != "" {
		t.Fatalf("stage plain = %d %s %s", code, out, errOut)
	}
	validateResultJSON(t, out)
	r := decodeResult(t, out)
	if r.Result != release.ResultStaged || len(r.Warnings) != 0 || r.Release == nil {
		t.Fatalf("plain result = %+v", r)
	}
	if _, err := os.Stat(logPath); err == nil {
		t.Fatal("warnings command ran without requires")
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}

	// With requires it runs with --game appended and the compose directory as cwd.
	requires := &release.Requires{
		AddonVersion: "0.4.0",
		Forms:        []release.RequireForm{{ID: "post_match", Version: 1}},
	}
	archive := packWithRequires(t, requires)
	code, out, errOut = runReleaseCmd(t, string(archive), "stage", "--game", "minimal-game", "--server", "prod-1", "--config-dir", env.configDir)
	if code != 0 || errOut != "" {
		t.Fatalf("stage requires = %d %s %s", code, out, errOut)
	}
	validateResultJSON(t, out)
	r = decodeResult(t, out)
	if r.Result != release.ResultStaged || len(r.Warnings) != 0 {
		t.Fatalf("requires result = %+v", r)
	}
	rawLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(rawLog)), "\n")
	want := []string{env.cfg.Compose.Directory, "--game", "minimal-game"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("warnings invocation = %#v, want %#v", got, want)
	}
}

func TestReleaseStageWarningsApplyAndTimerPaths(t *testing.T) {
	requires := &release.Requires{
		AddonVersion: "0.4.0",
		Forms:        []release.RequireForm{{ID: "post_match", Version: 1}},
	}
	env := setupReleaseEnv(t)
	env.setWarningsCommand(writeTestScript(t, "exit 1\n"))
	archive := packWithRequires(t, requires)
	code, out, errOut := runReleaseCmd(t, string(archive), "stage", "--game", "minimal-game", "--server", "prod-1",
		"--config-dir", env.configDir, "--apply")
	if code != 0 || errOut != "" {
		t.Fatalf("stage --apply = %d %s %s", code, out, errOut)
	}
	validateResultJSON(t, out)
	r := decodeResult(t, out)
	both := []string{release.WarningCouldNotCheckAddon, release.WarningCouldNotCheckForms}
	if r.Result != release.ResultApplied || r.Current == nil || !reflect.DeepEqual(warningCodes(r.Warnings), both) {
		t.Fatalf("stage --apply result = %+v", r)
	}
	if got, running, _ := env.fake.runningReleaseForTest(); !running || got != r.Current.ID {
		t.Fatalf("game not applied: running=%v release=%q", running, got)
	}

	// Timer/run path keeps warnings absent even when a warnings command is configured.
	env2 := setupReleaseEnv(t)
	env2.setWarningsCommand(writeTestScript(t, "exit 1\n"))
	archive2 := packWithRequires(t, requires)
	if code, out, errOut := runReleaseCmd(t, string(archive2), "stage", "--game", "minimal-game", "--server", "prod-1", "--config-dir", env2.configDir); code != 0 {
		t.Fatalf("stage waiting = %d %s %s", code, out, errOut)
	}
	code, out, errOut = runReleaseCmd(t, "", "run", "minimal-game.prod-1.tick", "--config-dir", env2.configDir)
	if code != 0 || errOut != "" {
		t.Fatalf("run tick = %d %s %s", code, out, errOut)
	}
	resultPath := filepath.Join(releaseRunDir, "minimal-game.prod-1.tick.json")
	raw, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"warnings"`) {
		t.Fatalf("timer result has warnings: %s", raw)
	}
	var tick resultJSON
	if err := json.Unmarshal(raw, &tick); err != nil {
		t.Fatal(err)
	}
	if tick.Result != release.ResultApplied || len(tick.Warnings) != 0 {
		t.Fatalf("tick result = %+v", tick)
	}
}

func tarManifestForTest(t *testing.T, archive []byte) *release.Manifest {
	t.Helper()
	tr := tar.NewReader(bytes.NewReader(archive))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			t.Fatal("manifest not found")
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Name != "release.json" {
			continue
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		mf, err := release.ParseManifest(body)
		if err != nil {
			t.Fatal(err)
		}
		return mf
	}
}

func TestReleasePackRequiresCLI(t *testing.T) {
	serverDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(serverDir, "game"), []byte("server"), 0o755); err != nil {
		t.Fatal(err)
	}
	var plain, withReq, reordered, addonOnly bytes.Buffer
	var errOut bytes.Buffer
	if code := releaseCmd([]string{"pack", "--server", serverDir, "--commit", "abcdef1234567"}, strings.NewReader(""), &plain, &errOut); code != 0 || errOut.Len() != 0 {
		t.Fatalf("plain pack = %d %s", code, errOut.String())
	}
	if code := releaseCmd([]string{"pack", "--server", serverDir, "--commit", "abcdef1234567",
		"--requires-addon-version", "0.4.0", "--requires-form", "z_form:2", "--requires-form", "a_form:1"},
		strings.NewReader(""), &withReq, &errOut); code != 0 || errOut.Len() != 0 {
		t.Fatalf("requires pack = %d %s", code, errOut.String())
	}
	if code := releaseCmd([]string{"pack", "--server", serverDir, "--commit", "abcdef1234567",
		"--requires-addon-version", "0.4.0", "--requires-form", "a_form:1", "--requires-form", "z_form:2"},
		strings.NewReader(""), &reordered, &errOut); code != 0 || errOut.Len() != 0 {
		t.Fatalf("reordered pack = %d %s", code, errOut.String())
	}
	if !bytes.Equal(withReq.Bytes(), reordered.Bytes()) {
		t.Fatal("pack requires output depends on flag order")
	}
	if bytes.Equal(plain.Bytes(), withReq.Bytes()) {
		t.Fatal("requires flags did not change archive bytes")
	}
	if mf := tarManifestForTest(t, plain.Bytes()); mf.Requires != nil {
		t.Fatalf("plain archive has requires = %+v", mf.Requires)
	}
	mf := tarManifestForTest(t, withReq.Bytes())
	if mf.Requires == nil || mf.Requires.AddonVersion != "0.4.0" ||
		!reflect.DeepEqual(mf.Requires.Forms, []release.RequireForm{{ID: "a_form", Version: 1}, {ID: "z_form", Version: 2}}) {
		t.Fatalf("requires = %+v", mf.Requires)
	}
	if code := releaseCmd([]string{"pack", "--server", serverDir, "--requires-addon-version", "0.4.0"},
		strings.NewReader(""), &addonOnly, &errOut); code != 0 {
		t.Fatalf("addon-only pack = %d %s", code, errOut.String())
	}
	if mf := tarManifestForTest(t, addonOnly.Bytes()); mf.Requires == nil || mf.Requires.Forms == nil || len(mf.Requires.Forms) != 0 {
		t.Fatalf("addon-only requires = %+v", mf.Requires)
	}

	for name, args := range map[string][]string{
		"form without addon":      {"--server", serverDir, "--requires-form", "a_form:1"},
		"invalid addon":           {"--server", serverDir, "--requires-addon-version", "0.4"},
		"invalid form syntax":     {"--server", serverDir, "--requires-addon-version", "0.4.0", "--requires-form", "a_form"},
		"invalid form version":    {"--server", serverDir, "--requires-addon-version", "0.4.0", "--requires-form", "a_form:0"},
		"duplicate form":          {"--server", serverDir, "--requires-addon-version", "0.4.0", "--requires-form", "a_form:1", "--requires-form", "a_form:2"},
		"duplicate addon version": {"--server", serverDir, "--requires-addon-version", "0.4.0", "--requires-addon-version", "0.5.0"},
	} {
		t.Run(name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			if code := releaseCmd(append([]string{"pack"}, args...), strings.NewReader(""), &out, &stderr); code != 2 || out.Len() != 0 {
				t.Fatalf("pack invalid = %d out=%d err=%s", code, out.Len(), stderr.String())
			}
		})
	}
}

func TestReleaseResultWarningsContract(t *testing.T) {
	schemaPath := filepath.Join("..", "..", "contracts", "release-result.schema.json")
	r := release.Result{
		Result: release.ResultStaged, Changed: boolPtr(true),
		Warnings: []release.Warning{
			{Code: release.WarningAddonVersionTooOld, Message: "old"},
			{Code: release.WarningFormNotRegistered, Message: "missing"},
			{Code: release.WarningCouldNotCheckAddon, Message: "unknown"},
			{Code: release.WarningCouldNotCheckForms, Message: "unknown"},
		},
	}
	data, err := json.Marshal(wireResult(r))
	if err != nil {
		t.Fatal(err)
	}
	validateAgainstSchema(t, schemaPath, data)
	bad, _ := json.Marshal(map[string]any{"schema": 1, "result": "staged", "warnings": []any{map[string]any{"code": "other", "message": "x"}}})
	rawSchema, _ := os.ReadFile(schemaPath)
	var schemaMap, val any
	_ = json.Unmarshal(rawSchema, &schemaMap)
	_ = json.Unmarshal(bad, &val)
	var errs []string
	validateSchemaValue(schemaMap, val, schemaMap.(map[string]any), "$", &errs)
	if len(errs) == 0 {
		t.Fatal("schema accepted unknown warning code")
	}
}
