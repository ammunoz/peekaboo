package release

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func tarReaderForTest(t *testing.T, data []byte) *tar.Reader {
	t.Helper()
	return tar.NewReader(bytes.NewReader(data))
}

func readManifestFromTarForTest(t *testing.T, tr *tar.Reader) *Manifest {
	t.Helper()
	for {
		h, err := tr.Next()
		if err == io.EOF {
			t.Fatal("manifest not found in archive")
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Name != archiveManifestName {
			continue
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		mf, err := ParseManifest(body)
		if err != nil {
			t.Fatal(err)
		}
		return mf
	}
}

func requiresTestManifestMap(t *testing.T) map[string]any {
	t.Helper()
	return archiveTestManifestMap(map[string]string{"server/game": "body"})
}

func encodeRequiresTest(t *testing.T, m map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseManifestRequiresRoundTrip(t *testing.T) {
	m := requiresTestManifestMap(t)
	m["requires"] = map[string]any{
		"addon_version": "0.4.0",
		"forms": []any{
			map[string]any{"id": "post_match", "version": 1},
			map[string]any{"id": "during_match", "version": 1000000},
		},
	}
	mf, err := ParseManifest(encodeRequiresTest(t, m))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if mf.Requires == nil || mf.Requires.AddonVersion != "0.4.0" || len(mf.Requires.Forms) != 2 ||
		mf.Requires.Forms[0] != (RequireForm{ID: "post_match", Version: 1}) ||
		mf.Requires.Forms[1] != (RequireForm{ID: "during_match", Version: 1000000}) {
		t.Fatalf("requires = %+v", mf.Requires)
	}
	data, err := json.Marshal(mf)
	if err != nil {
		t.Fatal(err)
	}
	again, err := ParseManifest(data)
	if err != nil {
		t.Fatalf("round-trip ParseManifest: %v", err)
	}
	if again.Requires == nil || len(again.Requires.Forms) != 2 || again.Requires.Forms[1].ID != "during_match" {
		t.Fatalf("round-trip requires = %+v", again.Requires)
	}

	// Empty forms array is accepted; a manifest without requires omits it.
	m = requiresTestManifestMap(t)
	m["requires"] = map[string]any{"addon_version": "1.0.0", "forms": []any{}}
	if mf, err := ParseManifest(encodeRequiresTest(t, m)); err != nil || mf.Requires == nil || len(mf.Requires.Forms) != 0 || mf.Requires.Forms == nil {
		t.Fatalf("empty forms = %+v, %v", mf, err)
	}
	plain, err := json.Marshal(&Manifest{Schema: 1, Commit: "unknown", Metadata: "", Files: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "requires") {
		t.Fatalf("nil requires was not omitted: %s", plain)
	}
}

func TestParseManifestRequiresRejects(t *testing.T) {
	valid := func() map[string]any {
		m := requiresTestManifestMap(t)
		m["requires"] = map[string]any{
			"addon_version": "0.4.0",
			"forms":         []any{map[string]any{"id": "post_match", "version": 1}},
		}
		return m
	}
	manyForms := func(n int) []any {
		out := make([]any, 0, n)
		for i := 0; i < n; i++ {
			id := "form_" + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26)) + string(rune('a'+(i/676)%26))
			out = append(out, map[string]any{"id": id, "version": 1})
		}
		return out
	}
	fileHash := archiveTestSHA("body")
	raw := func(requiresJSON string) []byte {
		return []byte(`{"schema":1,"commit":"unknown","metadata":"","files":{"server/game":"` + fileHash + `"},"requires":` + requiresJSON + `}`)
	}
	tests := []struct {
		name string
		data func() []byte
	}{
		{"requires null", func() []byte { return raw(`null`) }},
		{"requires array", func() []byte { return raw(`[]`) }},
		{"requires string", func() []byte { return raw(`"x"`) }},
		{"unknown requires key", func() []byte {
			m := valid()
			m["requires"].(map[string]any)["extra"] = 1
			return encodeRequiresTest(t, m)
		}},
		{"duplicate requires key", func() []byte {
			return raw(`{"addon_version":"0.4.0","addon_version":"0.4.0","forms":[]}`)
		}},
		{"missing addon_version", func() []byte { return raw(`{"forms":[]}`) }},
		{"missing forms", func() []byte { return raw(`{"addon_version":"0.4.0"}`) }},
		{"addon_version null", func() []byte { return raw(`{"addon_version":null,"forms":[]}`) }},
		{"addon_version number", func() []byte { return raw(`{"addon_version":4,"forms":[]}`) }},
		{"addon_version short", func() []byte { return raw(`{"addon_version":"0.4","forms":[]}`) }},
		{"addon_version prefix", func() []byte { return raw(`{"addon_version":"v0.4.0","forms":[]}`) }},
		{"addon_version leading zero", func() []byte { return raw(`{"addon_version":"00.4.0","forms":[]}`) }},
		{"addon_version suffix", func() []byte { return raw(`{"addon_version":"0.4.0-rc1","forms":[]}`) }},
		{"forms null", func() []byte { return raw(`{"addon_version":"0.4.0","forms":null}`) }},
		{"forms object", func() []byte { return raw(`{"addon_version":"0.4.0","forms":{}}`) }},
		{"forms count 65", func() []byte {
			m := valid()
			m["requires"].(map[string]any)["forms"] = manyForms(65)
			return encodeRequiresTest(t, m)
		}},
		{"forms count 64 ok", func() []byte {
			m := valid()
			m["requires"].(map[string]any)["forms"] = manyForms(64)
			return encodeRequiresTest(t, m)
		}},
		{"form null", func() []byte { return raw(`{"addon_version":"0.4.0","forms":[null]}`) }},
		{"form string", func() []byte { return raw(`{"addon_version":"0.4.0","forms":["x"]}`) }},
		{"form unknown key", func() []byte {
			return raw(`{"addon_version":"0.4.0","forms":[{"id":"post_match","version":1,"extra":1}]}`)
		}},
		{"form duplicate key", func() []byte {
			return raw(`{"addon_version":"0.4.0","forms":[{"id":"post_match","id":"post_match","version":1}]}`)
		}},
		{"form missing id", func() []byte { return raw(`{"addon_version":"0.4.0","forms":[{"version":1}]}`) }},
		{"form missing version", func() []byte { return raw(`{"addon_version":"0.4.0","forms":[{"id":"post_match"}]}`) }},
		{"form id null", func() []byte { return raw(`{"addon_version":"0.4.0","forms":[{"id":null,"version":1}]}`) }},
		{"form id uppercase", func() []byte { return raw(`{"addon_version":"0.4.0","forms":[{"id":"Post_Match","version":1}]}`) }},
		{"form id starts digit", func() []byte { return raw(`{"addon_version":"0.4.0","forms":[{"id":"1form","version":1}]}`) }},
		{"form id hyphen", func() []byte { return raw(`{"addon_version":"0.4.0","forms":[{"id":"post-match","version":1}]}`) }},
		{"form version null", func() []byte { return raw(`{"addon_version":"0.4.0","forms":[{"id":"post_match","version":null}]}`) }},
		{"form version string", func() []byte { return raw(`{"addon_version":"0.4.0","forms":[{"id":"post_match","version":"1"}]}`) }},
		{"form version fractional", func() []byte { return raw(`{"addon_version":"0.4.0","forms":[{"id":"post_match","version":1.0}]}`) }},
		{"form version zero", func() []byte { return raw(`{"addon_version":"0.4.0","forms":[{"id":"post_match","version":0}]}`) }},
		{"form version too large", func() []byte { return raw(`{"addon_version":"0.4.0","forms":[{"id":"post_match","version":1000001}]}`) }},
		{"form duplicate id", func() []byte {
			return raw(`{"addon_version":"0.4.0","forms":[{"id":"post_match","version":1},{"id":"post_match","version":2}]}`)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseManifest(tc.data())
			if tc.name == "forms count 64 ok" {
				if err != nil {
					t.Fatalf("ParseManifest: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("ParseManifest unexpectedly succeeded")
			}
		})
	}
}

func TestPackRequiresDeterministicSortedAndByteCompatible(t *testing.T) {
	server, web := packTestDirs(t)
	pack := func(requires *Requires) []byte {
		t.Helper()
		var buf bytes.Buffer
		err := Pack(PackOptions{
			ServerDir: server, WebDir: web, Commit: "abcdef0123456789",
			Requires: requires, Out: &buf,
		})
		if err != nil {
			t.Fatalf("Pack: %v", err)
		}
		return buf.Bytes()
	}
	plain := pack(nil)
	withRequires := pack(&Requires{
		AddonVersion: "0.4.0",
		Forms: []RequireForm{
			{ID: "z_form", Version: 2},
			{ID: "a_form", Version: 1},
		},
	})
	if !bytes.Equal(plain, pack(nil)) {
		t.Fatal("pack without requires is not deterministic")
	}
	if bytes.Equal(plain, withRequires) {
		t.Fatal("requires flags did not change the archive")
	}
	// Inspect manifest in the archive.
	tr := tarReaderForTest(t, withRequires)
	mf := readManifestFromTarForTest(t, tr)
	if mf.Requires == nil || mf.Requires.AddonVersion != "0.4.0" || len(mf.Requires.Forms) != 2 ||
		mf.Requires.Forms[0] != (RequireForm{ID: "a_form", Version: 1}) ||
		mf.Requires.Forms[1] != (RequireForm{ID: "z_form", Version: 2}) {
		t.Fatalf("requires = %+v", mf.Requires)
	}
	// Re-packing with forms in the other order yields the same bytes.
	reordered := pack(&Requires{
		AddonVersion: "0.4.0",
		Forms: []RequireForm{
			{ID: "a_form", Version: 1},
			{ID: "z_form", Version: 2},
		},
	})
	if !bytes.Equal(withRequires, reordered) {
		t.Fatal("pack with requires is not deterministic or not sorted")
	}
	// No requires key in a manifest packed without flags.
	tr = tarReaderForTest(t, plain)
	mf = readManifestFromTarForTest(t, tr)
	if mf.Requires != nil {
		t.Fatalf("plain manifest has requires: %+v", mf.Requires)
	}

	// Invalid requires are rejected.
	for _, bad := range []*Requires{
		{AddonVersion: "bad", Forms: []RequireForm{}},
		{AddonVersion: "0.4.0", Forms: []RequireForm{{ID: "post_match", Version: 0}}},
		{AddonVersion: "0.4.0", Forms: []RequireForm{{ID: "post_match", Version: 1}, {ID: "post_match", Version: 2}}},
	} {
		var buf bytes.Buffer
		if err := Pack(PackOptions{ServerDir: server, Out: &buf, Requires: bad}); err == nil {
			t.Fatalf("Pack accepted invalid requires %+v", bad)
		}
	}
}

func TestParseConfigWarningsCommand(t *testing.T) {
	with := replaceOnce(t, baseConfig, "web = true", `web = true
warnings_command = ["/usr/bin/docker", "compose", "exec", "-T", "peekaboo", "peekaboo", "release-info"]`)
	cfg, err := ParseConfig([]byte(with))
	if err != nil {
		t.Fatalf("ParseConfig warnings_command: %v", err)
	}
	if len(cfg.WarningsCommand) != 7 || cfg.WarningsCommand[0] != "/usr/bin/docker" {
		t.Fatalf("warnings_command = %#v", cfg.WarningsCommand)
	}
	for name, text := range map[string]string{
		"relative": replaceOnce(t, baseConfig, "web = true", "web = true\nwarnings_command = [\"docker\", \"compose\"]"),
		"empty":    replaceOnce(t, baseConfig, "web = true", "web = true\nwarnings_command = []"),
		"empty arg": replaceOnce(t, baseConfig, "web = true", `web = true
warnings_command = ["/usr/bin/docker", ""]`),
		"under dev": replaceOnce(t, baseConfig, "web = true", "web = true\nwarnings_command = [\"/dev/null\"]"),
		"not array": replaceOnce(t, baseConfig, "web = true", `web = true
warnings_command = "/usr/bin/docker"`),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseConfig([]byte(text)); err == nil {
				t.Fatal("ParseConfig accepted invalid warnings_command")
			}
		})
	}
}
