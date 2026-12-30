package manifest_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/model"
)

func repoPath(parts ...string) string {
	return filepath.Join(append([]string{"..", ".."}, parts...)...)
}

func TestValidFixtures(t *testing.T) {
	files, err := filepath.Glob(repoPath("testdata", "games", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 6 {
		t.Fatalf("expected 6 valid game fixtures, got %d", len(files))
	}
	files = append(files, repoPath("examples", "minimal-game", "peekaboo.json"))
	for _, f := range files {
		t.Run(filepath.Base(filepath.Dir(f))+"/"+filepath.Base(f), func(t *testing.T) {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			m, err := manifest.Parse(data)
			if err != nil {
				t.Fatalf("Parse(%s): %v", f, err)
			}
			if m.GameID == "" || m.DisplayName == "" || m.ManifestVersion != 1 {
				t.Fatalf("unexpected parsed manifest: %+v", m)
			}
			if err := manifest.Validate(data); err != nil {
				t.Fatalf("Validate: %v", err)
			}
			h1, err := manifest.Hash(data)
			if err != nil {
				t.Fatalf("Hash: %v", err)
			}
			// Re-formatting the JSON must not change the hash.
			var generic any
			if err := json.Unmarshal(data, &generic); err != nil {
				t.Fatal(err)
			}
			reformatted, err := json.MarshalIndent(generic, "", "    ")
			if err != nil {
				t.Fatal(err)
			}
			h2, err := manifest.Hash(reformatted)
			if err != nil {
				t.Fatalf("Hash reformatted: %v", err)
			}
			if h1 != h2 {
				t.Fatalf("hash changed with formatting: %s vs %s", h1, h2)
			}
		})
	}
}

func TestInvalidFixtures(t *testing.T) {
	type invalidCase struct {
		File    string `json:"file"`
		Pointer string `json:"pointer"`
	}
	raw, err := os.ReadFile(repoPath("testdata", "games", "invalid", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []invalidCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no invalid cases")
	}
	covered := map[string]bool{}
	for _, c := range cases {
		covered[c.File] = true
		t.Run(strings.TrimSuffix(c.File, ".json"), func(t *testing.T) {
			data, err := os.ReadFile(repoPath("testdata", "games", "invalid", c.File))
			if err != nil {
				t.Fatal(err)
			}
			_, err = manifest.Parse(data)
			if err == nil {
				t.Fatalf("Parse succeeded, want error at %q", c.Pointer)
			}
			var ve *manifest.ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("error is %T (%v), want *ValidationError", err, err)
			}
			if ve.Path != c.Pointer {
				t.Fatalf("error path = %q (%v), want %q", ve.Path, ve, c.Pointer)
			}
		})
	}
	files, err := filepath.Glob(repoPath("testdata", "games", "invalid", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		name := filepath.Base(f)
		if name == "cases.json" {
			continue
		}
		if !covered[name] {
			t.Errorf("invalid fixture %s has no entry in cases.json", name)
		}
	}
}

func TestGoldenManifestHash(t *testing.T) {
	var golden struct {
		Manifest string `json:"manifest"`
		Hash     string `json:"hash"`
	}
	raw, err := os.ReadFile(repoPath("contracts", "golden", "manifest-hash.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(golden.Hash, "sha256:") || len(golden.Hash) != len("sha256:")+64 {
		t.Fatalf("bad golden hash format: %q", golden.Hash)
	}
	manifestPath := filepath.Join(repoPath("contracts", "golden"), golden.Manifest)
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manifest.Parse(data); err != nil {
		t.Fatalf("golden manifest invalid: %v", err)
	}
	got, err := manifest.Hash(data)
	if err != nil {
		t.Fatal(err)
	}
	if got != golden.Hash {
		t.Fatalf("hash = %s, want golden %s", got, golden.Hash)
	}
}

func TestGoldenAuthVector(t *testing.T) {
	raw, err := os.ReadFile(repoPath("contracts", "golden", "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vec struct {
		GameID       string `json:"game_id"`
		ServerID     string `json:"server_id"`
		KeyID        string `json:"key_id"`
		Secret       string `json:"secret"`
		ClientNonce  string `json:"client_nonce"`
		ServerNonce  string `json:"server_nonce"`
		Transcript   string `json:"transcript"`
		ClientProof  string `json:"client_proof"`
		ServiceProof string `json:"service_proof"`
	}
	if err := json.Unmarshal(raw, &vec); err != nil {
		t.Fatal(err)
	}
	keyID, secret, err := model.DecodeAuthKey([]byte(`{"key_id":"` + vec.KeyID + `","secret":"` + vec.Secret + `"}`))
	if err != nil {
		t.Fatalf("DecodeAuthKey: %v", err)
	}
	if keyID != vec.KeyID {
		t.Fatalf("key_id = %q, want %q", keyID, vec.KeyID)
	}
	if len(secret) != 32 {
		t.Fatalf("secret len = %d, want 32", len(secret))
	}
	clientNonce, err := base64.RawURLEncoding.DecodeString(vec.ClientNonce)
	if err != nil || len(clientNonce) != 32 {
		t.Fatalf("client_nonce invalid: len=%d err=%v", len(clientNonce), err)
	}
	serverNonce, err := base64.RawURLEncoding.DecodeString(vec.ServerNonce)
	if err != nil || len(serverNonce) != 32 {
		t.Fatalf("server_nonce invalid: len=%d err=%v", len(serverNonce), err)
	}
	transcript := model.Transcript(vec.GameID, vec.ServerID, vec.KeyID, vec.ClientNonce, vec.ServerNonce)
	if transcript != vec.Transcript {
		t.Fatalf("transcript mismatch:\n got %q\nwant %q", transcript, vec.Transcript)
	}
	if got := model.Proof(secret, "C", transcript); got != vec.ClientProof {
		t.Fatalf("client proof = %s, want %s", got, vec.ClientProof)
	}
	if got := model.Proof(secret, "S", transcript); got != vec.ServiceProof {
		t.Fatalf("service proof = %s, want %s", got, vec.ServiceProof)
	}
}

func TestCanonicalAndHash(t *testing.T) {
	got, err := manifest.Canonical([]byte(`{ "b": 1, "a": [ 2, 3 ] }`))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"a":[2,3],"b":1}` {
		t.Fatalf("Canonical = %s", got)
	}
	got, err = manifest.Canonical([]byte("{\n  \"html\": \"<b>&</b>\"\n}"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"html":"<b>&</b>"}` {
		t.Fatalf("Canonical should not escape HTML: %s", got)
	}
	if _, err := manifest.Canonical([]byte(`{"a":1} trailing`)); err == nil {
		t.Fatal("Canonical accepted trailing data")
	}

	h, err := manifest.Hash([]byte(`{"a": 1}`))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(`{"a":1}`))
	want := "sha256:" + hex.EncodeToString(sum[:])
	if h != want {
		t.Fatalf("Hash = %s, want %s", h, want)
	}
}

func TestRulesVersionImmutability(t *testing.T) {
	data, err := os.ReadFile(repoPath("examples", "minimal-game", "peekaboo.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	existing := map[string]string{}
	for _, a := range m.Activities {
		h, err := manifest.ActivityDefinitionHash(a)
		if err != nil {
			t.Fatal(err)
		}
		existing[manifest.ActivityRulesKey(a.ID, a.RulesVersion)] = h
	}
	if err := manifest.CheckRulesVersion(existing, m); err != nil {
		t.Fatalf("CheckRulesVersion same definition: %v", err)
	}

	changed := *m
	changed.Activities = append([]manifest.Activity(nil), m.Activities...)
	changed.Activities[0] = m.Activities[0]
	changed.Activities[0].Stats = []manifest.Stat{{Key: "full_bag2", Type: "flag"}}
	if err := manifest.CheckRulesVersion(existing, &changed); err == nil {
		t.Fatal("CheckRulesVersion accepted changed definition under same rules_version")
	}

	bumped := changed
	bumped.Activities = []manifest.Activity{changed.Activities[0]}
	bumped.Activities[0].RulesVersion = "gather-2"
	if err := manifest.CheckRulesVersion(existing, &bumped); err != nil {
		t.Fatalf("CheckRulesVersion with new rules_version: %v", err)
	}
}

func TestParseDefaults(t *testing.T) {
	data, err := os.ReadFile(repoPath("testdata", "games", "single-player.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if m.PlayerIdentity != "seat" {
		t.Fatalf("player_identity default = %q, want seat", m.PlayerIdentity)
	}
	if m.Client == nil || m.Client.Consent.Analytics != "opt_in" {
		t.Fatalf("client consent = %+v", m.Client)
	}
	if m.Client.Consent.Diagnostics != "opt_out" {
		t.Fatalf("diagnostics default = %q, want opt_out", m.Client.Consent.Diagnostics)
	}
	if len(m.Client.Events) != 1 || m.Client.Events[0].Version != 1 {
		t.Fatalf("client events = %+v", m.Client.Events)
	}
}

func TestFeedbackManifestParse(t *testing.T) {
	data := []byte(`{
		"manifest_version": 1,
		"game_id": "feedback-game",
		"display_name": "Feedback Game",
		"capabilities": ["feedback"],
		"feedback": [
			{
				"id": "post_match",
				"version": 1,
				"label": "Post-match",
				"headline": "fun",
				"questions": [
					{"key": "comment", "type": "string", "max_len": 100, "label": "Anything else?"},
					{"key": "fun", "type": "int", "min": 1, "max": 5, "label": "How fun?"}
				]
			},
			{
				"id": "post_match",
				"version": 2,
				"anonymous": true,
				"questions": [
					{"key": "fair", "type": "float", "min": 0, "max": 10}
				]
			}
		]
	}`)
	m, err := manifest.Parse(data)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(m.Feedback) != 2 {
		t.Fatalf("feedback forms = %d, want 2", len(m.Feedback))
	}
	v1 := m.FeedbackForm("post_match", 1)
	if v1 == nil {
		t.Fatal("FeedbackForm(post_match, 1) = nil")
	}
	if len(v1.Questions) != 2 || v1.Questions[0].Key != "comment" || v1.Questions[1].Key != "fun" {
		t.Fatalf("question order = %+v", v1.Questions)
	}
	if v1.Questions[1].Min == nil || *v1.Questions[1].Min != 1 || v1.Questions[1].Max == nil || *v1.Questions[1].Max != 5 {
		t.Fatalf("min/max = %+v", v1.Questions[1])
	}
	v2 := m.FeedbackForm("post_match", 2)
	if v2 == nil || !v2.Anonymous || v2.Questions[0].Type != manifest.TypeFloat {
		t.Fatalf("FeedbackForm(post_match, 2) = %+v", v2)
	}
	if m.FeedbackForm("post_match", 3) != nil {
		t.Fatal("FeedbackForm(post_match, 3) should be nil")
	}

	none, err := os.ReadFile(repoPath("testdata", "games", "single-player.json"))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := manifest.Parse(none)
	if err != nil {
		t.Fatal(err)
	}
	if len(plain.Feedback) != 0 {
		t.Fatalf("manifest without feedback has %d forms", len(plain.Feedback))
	}
}

func TestFeedbackDefinitionHash(t *testing.T) {
	f1 := manifest.FeedbackForm{
		ID: "post_match", Version: 1,
		Questions: []manifest.FeedbackQuestion{
			{Key: "fun", Type: manifest.TypeInt},
			{Key: "again", Type: manifest.TypeBool},
		},
	}
	f2 := f1
	f2.Questions = []manifest.FeedbackQuestion{
		{Key: "again", Type: manifest.TypeBool},
		{Key: "fun", Type: manifest.TypeInt},
	}
	def1, h1, err := manifest.FeedbackDefinition(f1)
	if err != nil {
		t.Fatal(err)
	}
	def1b, h1b, err := manifest.FeedbackDefinition(f1)
	if err != nil {
		t.Fatal(err)
	}
	if h1 != h1b || def1 != def1b {
		t.Fatalf("definition not deterministic: %q %s vs %q %s", def1, h1, def1b, h1b)
	}
	_, h2, err := manifest.FeedbackDefinition(f2)
	if err != nil {
		t.Fatal(err)
	}
	if h1 == h2 {
		t.Fatalf("reordering questions did not change hash: %s", h1)
	}
	var decoded manifest.FeedbackForm
	if err := json.Unmarshal([]byte(def1), &decoded); err != nil {
		t.Fatalf("definition is not valid JSON: %v", err)
	}
	if len(decoded.Questions) != 2 || decoded.Questions[0].Key != "fun" {
		t.Fatalf("definition round-trip = %+v", decoded)
	}
}

func TestReservedKeys(t *testing.T) {
	for _, k := range []string{"name", "player_name", "display_name", "username", "code", "lobby_code", "room_code", "ip", "ip_address", "address", "token", "session_token", "email", "Name"} {
		if !manifest.IsReservedKey(k) {
			t.Errorf("%q should be reserved", k)
		}
	}
	for _, k := range []string{"seat", "score", "label", "kind", "activity"} {
		if manifest.IsReservedKey(k) {
			t.Errorf("%q should not be reserved", k)
		}
	}
}
