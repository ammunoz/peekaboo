package agentws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

func jsonPointer(path string) string {
	if path == "" {
		return ""
	}
	parts := strings.Split(path, ".")
	for i, p := range parts {
		p = strings.ReplaceAll(p, "~", "~0")
		p = strings.ReplaceAll(p, "/", "~1")
		parts[i] = p
	}
	return "/" + strings.Join(parts, "/")
}

func (c *connection) handleDeclarations(env *Envelope) {
	if c.hello == nil {
		_ = c.sendError("hello_required", "send hello before declarations", false, "")
		return
	}
	m, err := manifest.Parse(env.Body)
	if err != nil {
		ref := ""
		var ve *manifest.ValidationError
		if errors.As(err, &ve) {
			ref = jsonPointer(ve.Path)
		}
		_ = c.sendError("invalid_declaration", err.Error(), false, ref)
		return
	}
	if m.GameID != c.gameID {
		_ = c.sendError("invalid_declaration", fmt.Sprintf("/game_id: manifest game_id %q does not match connection game_id %q", m.GameID, c.gameID), false, "/game_id")
		return
	}
	canonical, err := manifest.Canonical(env.Body)
	if err != nil {
		_ = c.sendError("invalid_declaration", err.Error(), false, "")
		return
	}
	hash, err := manifest.Hash(env.Body)
	if err != nil {
		_ = c.sendError("invalid_declaration", err.Error(), false, "")
		return
	}

	// Activity rules immutability: the same (activity, rules_version) with a
	// different definition is rejected.
	if c.srv.store != nil {
		ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
		existing, err := c.srv.store.GetActivityRules(ctx, c.gameID)
		cancel()
		if err != nil {
			_ = c.sendError("store_error", err.Error(), false, "")
			return
		}
		if err := manifest.CheckRulesVersion(existing, m); err != nil {
			_ = c.sendError("invalid_declaration", err.Error(), false, "/activities")
			return
		}
	}

	if c.srv.store != nil {
		if err := c.registerFeedbackForms(m); err != nil {
			if errors.Is(err, store.ErrFeedbackFormConflict) {
				_ = c.sendError("invalid_declaration", err.Error(), false, "/feedback")
			} else {
				_ = c.sendError("store_error", err.Error(), false, "")
			}
			return
		}
	}

	if c.srv.store != nil {
		if err := c.persistDeclarations(m, canonical, hash); err != nil {
			_ = c.sendError("store_error", err.Error(), false, "")
			return
		}
	}

	c.manifest = m
	c.manifestHash = hash
	c.declared = true
	c.srv.hub.SetDeclared(c.gameID, c.serverID, hash, hash, manifestCommands(m))

	warnings := []string{}
	_ = c.writeEnvelope(c.ctx, "declarations_ok", DeclarationsOKBody{
		SchemaHash: hash,
		Warnings:   warnings,
	})
}

func (c *connection) registerFeedbackForms(m *manifest.Manifest) error {
	if len(m.Feedback) == 0 {
		return nil
	}
	now := c.srv.nowMS()
	rows := make([]store.FeedbackFormRow, 0, len(m.Feedback))
	for _, f := range m.Feedback {
		def, hash, err := manifest.FeedbackDefinition(f)
		if err != nil {
			return err
		}
		rows = append(rows, store.FeedbackFormRow{
			FormID:      f.ID,
			Version:     f.Version,
			Hash:        hash,
			Definition:  def,
			FirstSeenAt: now,
		})
	}
	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	return c.srv.store.RegisterFeedbackForms(ctx, c.gameID, rows)
}

func (c *connection) persistDeclarations(m *manifest.Manifest, canonical []byte, hash string) error {
	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	st := c.srv.store
	now := c.srv.nowMS()

	if _, err := st.PutManifest(ctx, c.gameID, hash, string(canonical), now, "server:"+c.serverID); err != nil {
		return err
	}
	for _, a := range m.Activities {
		defHash, err := manifest.ActivityDefinitionHash(a)
		if err != nil {
			return err
		}
		if _, err := st.PutActivityRule(ctx, c.gameID, a.ID, a.RulesVersion, defHash); err != nil {
			return err
		}
	}

	game, err := st.GetGame(ctx, c.gameID)
	if errors.Is(err, store.ErrNotFound) {
		if err := st.UpsertGame(ctx, c.gameID, m.DisplayName, now); err != nil {
			return err
		}
		game = &store.Game{GameID: c.gameID, DisplayName: m.DisplayName}
	} else if err != nil {
		return err
	}
	prev := game.CurrentManifestHash
	if prev != hash {
		if err := st.SetCurrentManifest(ctx, c.gameID, hash); err != nil {
			return err
		}
		servers, err := st.ListServers(ctx, c.gameID)
		if err != nil {
			return err
		}
		for _, srv := range servers {
			if srv.ServerID != c.serverID {
				_ = st.SetServerDrift(ctx, c.gameID, srv.ServerID, 1)
			}
		}
		if prev != "" {
			oldBody := ""
			if old, err := st.GetManifest(ctx, c.gameID, prev); err == nil {
				oldBody = old.Body
			}
			params, _ := json.Marshal(map[string]any{
				"from":      prev,
				"to":        hash,
				"server_id": c.serverID,
				"diff":      diffJSON(oldBody, string(canonical)),
			})
			if err := st.InsertAudit(ctx, store.AuditEntry{
				At:       now,
				Actor:    "server:" + c.serverID,
				Role:     "server",
				Action:   "manifest.changed",
				GameID:   c.gameID,
				ServerID: c.serverID,
				Target:   "manifest/" + hash,
				Params:   string(params),
				Result:   "ok",
			}); err != nil {
				return err
			}
		}
	}
	if err := st.SetServerDrift(ctx, c.gameID, c.serverID, 0); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if c.runID != "" {
		if err := st.SetRunManifestHash(ctx, c.gameID, c.serverID, c.runID, hash); err != nil {
			return err
		}
	}
	return nil
}

// diffJSON returns the JSON pointer paths where two canonical JSON documents
// differ. Empty or unparseable bodies yield a coarse root difference.
func diffJSON(oldBody, newBody string) []string {
	if oldBody == "" {
		return []string{"/"}
	}
	var oldV, newV any
	if err := json.Unmarshal([]byte(oldBody), &oldV); err != nil {
		return []string{"/"}
	}
	if err := json.Unmarshal([]byte(newBody), &newV); err != nil {
		return []string{"/"}
	}
	var out []string
	diffValue("", oldV, newV, &out)
	if len(out) > 200 {
		out = out[:200]
	}
	return out
}

func diffValue(path string, a, b any, out *[]string) {
	if len(*out) >= 200 {
		return
	}
	am, aOK := a.(map[string]any)
	bm, bOK := b.(map[string]any)
	if aOK && bOK {
		keys := map[string]bool{}
		for k := range am {
			keys[k] = true
		}
		for k := range bm {
			keys[k] = true
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			esc := strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1")
			diffValue(path+"/"+esc, am[k], bm[k], out)
		}
		return
	}
	as, aArr := a.([]any)
	bs, bArr := b.([]any)
	if aArr && bArr {
		n := len(as)
		if len(bs) > n {
			n = len(bs)
		}
		for i := 0; i < n; i++ {
			var av, bv any
			if i < len(as) {
				av = as[i]
			}
			if i < len(bs) {
				bv = bs[i]
			}
			diffValue(fmt.Sprintf("%s/%d", path, i), av, bv, out)
		}
		return
	}
	// Compare scalar (or mismatched type) values via canonical-ish JSON.
	aj, _ := json.Marshal(a)
	bj, _ := json.Marshal(b)
	if string(aj) != string(bj) {
		p := path
		if p == "" {
			p = "/"
		}
		*out = append(*out, p)
	}
}
