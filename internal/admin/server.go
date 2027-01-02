// Package admin implements Peekaboo's HTTP admin API, auth and static UI.
package admin

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ammunoz/peekaboo/internal/audit"
	"github.com/ammunoz/peekaboo/internal/commands"
	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/ops"
	"github.com/ammunoz/peekaboo/internal/store"
	"github.com/ammunoz/peekaboo/web"
)

// Admin request header names.
const (
	HeaderLogin  = "Tailscale-User-Login"
	HeaderFunnel = "Tailscale-Funnel-Request"
	HeaderCSRF   = "X-Peekaboo-CSRF"
	CookieName   = "pb_session"
)

// MaxBodyBytes caps JSON request bodies (1 MiB).
const MaxBodyBytes = 1 << 20

// Config configures the admin server.
type Config struct {
	Store         *store.Store
	Hub           *hub.Hub
	TailscaleHost string
	// TailscaleProtocol is "https" (the default when empty) or "http";
	// any value other than "http" uses HTTPS.
	TailscaleProtocol string
	Dev               bool
	DevLogin          string
	Grants            config.Grants
	UI                fs.FS
	Now               func() time.Time
	RawDays           int
	Heartbeat         time.Duration
	SampleEvery       time.Duration
	Logger            *slog.Logger
	Commands          *commands.Manager
	Ops               *ops.Manager
	// UpdateStatusPath overrides the Docker image updater status file path.
	UpdateStatusPath string
	// BackupHookPath overrides the off-site backup hook status file path.
	BackupHookPath string
}

type principal struct {
	login string
	csrf  string
}

type ctxKey int

const (
	ctxKeyPrincipal ctxKey = iota
	ctxKeyRequestID
)

// Server is the admin HTTP handler.
type Server struct {
	st               *store.Store
	hub              *hub.Hub
	tailscale        string
	scheme           string
	dev              bool
	devLogin         string
	grants           config.Grants
	ui               fs.FS
	now              func() time.Time
	heartbeat        time.Duration
	sampleEvery      time.Duration
	logger           *slog.Logger
	secret           []byte
	history          *History
	audit            *audit.Writer
	mux              *http.ServeMux
	cancel           context.CancelFunc
	wg               sync.WaitGroup
	subID            int
	closeOnce        sync.Once
	commands         *commands.Manager
	ops              *ops.Manager
	updateStatusPath string
	backupHookPath   string
	rawDays          int
}

// New creates an admin server and starts its history sampler.
func New(cfg Config) *Server {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Hub == nil {
		cfg.Hub = hub.New(hub.WithStore(cfg.Store), hub.WithClock(cfg.Now))
	}
	if cfg.UI == nil {
		cfg.UI = web.FS()
	}
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = 20 * time.Second
	}
	if cfg.SampleEvery <= 0 {
		cfg.SampleEvery = 5 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		panic("admin: crypto/rand failed: " + err.Error())
	}
	rawDays := cfg.RawDays
	if rawDays <= 0 {
		rawDays = 90
	}
	updateStatusPath := cfg.UpdateStatusPath
	if updateStatusPath == "" {
		updateStatusPath = DefaultUpdateStatusPath
	}
	backupHookPath := cfg.BackupHookPath
	if backupHookPath == "" {
		backupHookPath = DefaultBackupHookPath
	}
	scheme := strings.ToLower(strings.TrimSpace(cfg.TailscaleProtocol))
	if scheme != config.TailscaleProtocolHTTP {
		scheme = config.TailscaleProtocolHTTPS
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		st:               cfg.Store,
		hub:              cfg.Hub,
		tailscale:        strings.TrimSpace(cfg.TailscaleHost),
		scheme:           scheme,
		dev:              cfg.Dev,
		devLogin:         strings.TrimSpace(cfg.DevLogin),
		grants:           cfg.Grants,
		ui:               cfg.UI,
		now:              cfg.Now,
		heartbeat:        cfg.Heartbeat,
		sampleEvery:      cfg.SampleEvery,
		rawDays:          rawDays,
		logger:           cfg.Logger,
		secret:           secret,
		updateStatusPath: updateStatusPath,
		backupHookPath:   backupHookPath,
		history:          NewHistory(cfg.Now),
		audit:            audit.New(cfg.Store).WithClock(cfg.Now),
		mux:              http.NewServeMux(),
		cancel:           cancel,
	}
	if cfg.Commands == nil {
		cfg.Commands = commands.New(commands.Config{Store: cfg.Store, Hub: cfg.Hub, Now: cfg.Now})
	}
	s.commands = cfg.Commands
	s.commands.Start()
	if cfg.Ops == nil {
		cfg.Ops = ops.New(ops.Config{Store: cfg.Store, Hub: cfg.Hub, Now: cfg.Now})
	}
	s.ops = cfg.Ops
	s.routes()
	s.subID = cfg.Hub.Subscribe(s.onHubEvent)
	s.wg.Add(1)
	go s.sampleLoop(ctx)
	return s
}

// Close stops background work and unsubscribes from the hub.
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		s.cancel()
		s.hub.Unsubscribe(s.subID)
		s.wg.Wait()
		if s.commands != nil {
			s.commands.Close()
		}
	})
}

// History exposes the in-memory gauge history (used by tests and handlers).
func (s *Server) History() *History { return s.history }

func (s *Server) nowMS() int64 { return s.now().UnixMilli() }

func (s *Server) sampleLoop(ctx context.Context) {
	defer s.wg.Done()
	t := time.NewTicker(s.sampleEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			now := s.nowMS()
			for _, st := range s.hub.List() {
				s.recordGauges(st.GameID, st.ServerID, st.Gauges, now)
			}
		}
	}
}

func (s *Server) recordGauges(gameID, serverID string, gauges map[string]float64, ts int64) {
	for k, v := range gauges {
		s.history.Record(gameID, serverID, k, ts, v)
	}
}

func (s *Server) onHubEvent(ev hub.Event) {
	ts := ev.At
	if ts == 0 {
		ts = s.nowMS()
	}
	switch d := ev.Data.(type) {
	case map[string]float64:
		s.recordGauges(ev.GameID, ev.ServerID, d, ts)
	case hub.State:
		s.recordGauges(ev.GameID, ev.ServerID, d.Gauges, ts)
	case map[string]any:
		if st, ok := d["state"].(hub.State); ok {
			s.recordGauges(ev.GameID, ev.ServerID, st.Gauges, ts)
		}
	}
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /api/v1/me", s.handleMe)
	s.mux.HandleFunc("GET /api/v1/nav", s.handleNav)
	s.mux.HandleFunc("GET /api/v1/update-status", s.handleUpdateStatus)
	s.mux.HandleFunc("GET /api/v1/games/{g}/overview", s.handleOverview)
	s.mux.HandleFunc("GET /api/v1/games/{g}/timeseries", s.handleTimeseries)
	s.mux.HandleFunc("GET /api/v1/games/{g}/servers", s.handleServers)
	s.mux.HandleFunc("GET /api/v1/games/{g}/live", s.handleLive)
	s.mux.HandleFunc("GET /api/v1/games/{g}/matches", s.handleMatches)
	s.mux.HandleFunc("GET /api/v1/games/{g}/scores", s.handleScores)
	s.mux.HandleFunc("GET /api/v1/games/{g}/participation", s.handleParticipation)
	s.mux.HandleFunc("GET /api/v1/games/{g}/departures", s.handleDepartures)
	s.mux.HandleFunc("GET /api/v1/games/{g}/players", s.handlePlayers)
	s.mux.HandleFunc("GET /api/v1/games/{g}/players/{ref}", s.handlePlayerDetail)
	s.mux.HandleFunc("GET /api/v1/games/{g}/engagement", s.handleEngagement)
	s.mux.HandleFunc("GET /api/v1/games/{g}/feedback/forms", s.handleFeedbackForms)
	s.mux.HandleFunc("GET /api/v1/games/{g}/feedback/summary", s.handleFeedbackSummary)
	s.mux.HandleFunc("GET /api/v1/games/{g}/feedback/responses", s.handleFeedbackResponses)
	s.mux.HandleFunc("GET /api/v1/games/{g}/feedback/responses/{id}", s.handleFeedbackResponseDetail)
	s.mux.HandleFunc("POST /api/v1/games/{g}/feedback/responses/{id}/review", s.handleFeedbackReview)
	s.mux.HandleFunc("DELETE /api/v1/games/{g}/feedback/responses/{id}", s.handleFeedbackDelete)
	s.mux.HandleFunc("POST /api/v1/games/{g}/explore", s.handleExplore)
	s.mux.HandleFunc("GET /api/v1/games/{g}/errors", s.handleErrors)
	s.mux.HandleFunc("GET /api/v1/games/{g}/errors/{id}", s.handleErrorDetail)
	s.mux.HandleFunc("POST /api/v1/games/{g}/errors/{id}/status", s.handleErrorStatus)
	s.mux.HandleFunc("GET /api/v1/games/{g}/commands", s.handleCommandsList)
	s.mux.HandleFunc("GET /api/v1/games/{g}/commands/{id}", s.handleCommandsGet)
	s.mux.HandleFunc("POST /api/v1/games/{g}/commands", s.handleCommandsCreate)
	s.mux.HandleFunc("GET /api/v1/games/{g}/ops", s.handleOpsGet)
	s.mux.HandleFunc("POST /api/v1/games/{g}/ops/preview", s.handleOpsPreview)
	s.mux.HandleFunc("POST /api/v1/games/{g}/ops", s.handleOpsAction)
	s.mux.HandleFunc("GET /api/v1/games/{g}/ops/jobs/{id}", s.handleOpsJob)
	s.mux.HandleFunc("GET /api/v1/games/{g}/alerts", s.handleAlertsList)
	s.mux.HandleFunc("POST /api/v1/games/{g}/alerts/{id}/ack", s.handleAlertAck)
	s.mux.HandleFunc("POST /api/v1/games/{g}/alerts/{id}/resolve", s.handleAlertResolve)
	s.mux.HandleFunc("GET /api/v1/games/{g}/alert-rules", s.handleAlertRulesList)
	s.mux.HandleFunc("PUT /api/v1/games/{g}/alert-rules/{rule_id}", s.handleAlertRuleUpdate)
	s.mux.HandleFunc("GET /api/v1/games/{g}/releases", s.handleReleases)
	s.mux.HandleFunc("GET /api/v1/games/{g}/releases/compare", s.handleReleaseCompare)
	s.mux.HandleFunc("GET /api/v1/games/{g}/audience/installs", s.handleAudienceInstalls)
	s.mux.HandleFunc("GET /api/v1/games/{g}/audience/performance", s.handleAudiencePerformance)
	s.mux.HandleFunc("GET /api/v1/audit", s.handleAudit)
	s.mux.HandleFunc("GET /api/v1/stream", s.handleStream)
	// Unknown /api paths and method mismatches fall through to ServeMux's
	// 404/405, which apiWriter rewrites to JSON.
}

// ServeHTTP dispatches /api to the authenticated API, /v1 to 404 and
// everything else to the embedded UI with SPA fallback.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.URL.Path == "/healthz" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api" {
		s.serveAPI(w, r)
		return
	}
	if r.URL.Path == "/v1" || strings.HasPrefix(r.URL.Path, "/v1/") {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	s.serveStatic(w, r)
}

func (s *Server) serveStatic(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; frame-ancestors 'none'")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	p := path.Clean("/" + r.URL.Path)
	name := strings.TrimPrefix(p, "/")
	if name != "" {
		if info, err := fs.Stat(s.ui, name); err == nil && !info.IsDir() {
			s.serveUIFile(w, r, name, info)
			return
		}
	}
	// SPA fallback.
	info, err := fs.Stat(s.ui, "index.html")
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	s.serveUIFile(w, r, "index.html", info)
}

func (s *Server) serveUIFile(w http.ResponseWriter, r *http.Request, name string, info fs.FileInfo) {
	f, err := s.ui.Open(name)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	ct := mime.TypeByExtension(path.Ext(name))
	switch path.Ext(name) {
	case ".html":
		ct = "text/html; charset=utf-8"
	case ".js":
		ct = "text/javascript; charset=utf-8"
	case ".css":
		ct = "text/css; charset=utf-8"
	case ".svg":
		ct = "image/svg+xml"
	case ".json":
		ct = "application/json"
	case ".woff2":
		ct = "font/woff2"
	case "":
		ct = "application/octet-stream"
	}
	if ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	http.ServeContent(w, r, name, info.ModTime(), bytes.NewReader(data))
}

// --- API auth / CSRF ---

func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request) {
	rid := newRequestID()
	aw := &apiWriter{ResponseWriter: w}
	login, status, reason := s.authenticate(r)
	if status != 0 {
		s.auditDenied(r, login, "none", "auth.authenticate", "", r.URL.Path, map[string]any{"reason": reason}, rid)
		writeError(aw, status, reason)
		return
	}
	p := &principal{login: login, csrf: s.csrfToken(login)}
	if isMutation(r.Method) {
		if reason, ok := s.checkCSRF(r, p); !ok {
			s.auditDenied(r, p.login, "none", "csrf."+reason, "", r.URL.Path, nil, rid)
			writeError(aw, http.StatusForbidden, "forbidden")
			return
		}
	}
	ctx := context.WithValue(r.Context(), ctxKeyPrincipal, p)
	ctx = context.WithValue(ctx, ctxKeyRequestID, rid)
	s.mux.ServeHTTP(aw, r.WithContext(ctx))
}

func isMutation(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	default:
		return true
	}
}

// authenticate checks peer, headers and Host. It
// returns the login and 0 on success, or an HTTP status and reason on failure.
func (s *Server) authenticate(r *http.Request) (login string, status int, reason string) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if !config.IsLoopbackHost(host) {
		return firstNonEmpty(r.Header.Get(HeaderLogin)), http.StatusForbidden, "forbidden"
	}
	if len(r.Header.Values(HeaderFunnel)) > 0 {
		return firstNonEmpty(r.Header.Get(HeaderLogin)), http.StatusForbidden, "forbidden"
	}
	login = strings.TrimSpace(r.Header.Get(HeaderLogin))
	if login == "" && s.dev && s.devLogin != "" {
		login = s.devLogin
	}
	if login == "" {
		return "", http.StatusUnauthorized, "unauthorized"
	}
	if !s.hostAllowed(r.Host) {
		return login, http.StatusForbidden, "forbidden"
	}
	return login, 0, ""
}

func firstNonEmpty(v string) string { return strings.TrimSpace(v) }

func (s *Server) hostAllowed(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" {
		return false
	}
	if s.dev {
		h := host
		if hh, _, err := net.SplitHostPort(host); err == nil {
			h = hh
		}
		return config.IsLoopbackHost(h)
	}
	if s.tailscale == "" {
		return false
	}
	return strings.EqualFold(host, s.tailscale)
}

func (s *Server) csrfToken(login string) string {
	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte(login))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) checkCSRF(r *http.Request, p *principal) (string, bool) {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" || !s.originAllowed(origin, r.Host) {
		return "origin", false
	}
	got := r.Header.Get(HeaderCSRF)
	if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(p.csrf)) != 1 {
		return "token", false
	}
	return "", true
}

func (s *Server) originAllowed(origin, reqHost string) bool {
	lo := strings.ToLower(strings.TrimSpace(origin))
	if s.dev {
		return lo == "http://"+strings.ToLower(reqHost) || lo == "https://"+strings.ToLower(reqHost)
	}
	if s.tailscale == "" {
		return false
	}
	return lo == s.scheme+"://"+strings.ToLower(s.tailscale)
}

// --- context / response helpers ---

func principalFrom(r *http.Request) *principal {
	p, _ := r.Context().Value(ctxKeyPrincipal).(*principal)
	if p == nil {
		return &principal{}
	}
	return p
}

func requestIDFrom(r *http.Request) string {
	rid, _ := r.Context().Value(ctxKeyRequestID).(string)
	return rid
}

func newRequestID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "rq_0"
	}
	return "rq_" + hex.EncodeToString(b)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeRawJSON(w http.ResponseWriter, status int, raw []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
	_, _ = w.Write([]byte("\n"))
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]any{"error": code})
}

// apiWriter turns ServeMux's plain-text 404/405 responses into JSON.
type apiWriter struct {
	http.ResponseWriter
	code      int
	wrote     bool
	intercept bool
}

func (w *apiWriter) WriteHeader(code int) {
	if w.wrote {
		return
	}
	w.code = code
	if code >= 400 && w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	if code == http.StatusNotFound || code == http.StatusMethodNotAllowed {
		ct := w.Header().Get("Content-Type")
		if ct == "" || strings.HasPrefix(ct, "text/plain") {
			w.intercept = true
			w.Header().Set("Content-Type", "application/json")
		}
	}
	w.ResponseWriter.WriteHeader(code)
	w.wrote = true
}

func (w *apiWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if w.intercept {
		msg := "not_found"
		if w.code == http.StatusMethodNotAllowed {
			msg = "method_not_allowed"
		}
		return w.ResponseWriter.Write([]byte(`{"error":"` + msg + `"}` + "\n"))
	}
	return w.ResponseWriter.Write(b)
}

func (w *apiWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// decodeBody reads a bounded JSON body into dst, rejecting unknown fields and
// trailing data. It writes an error response and returns false on failure.
func decodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, MaxBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large")
			return false
		}
		if errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid_body")
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid_body")
		return false
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid_body")
		return false
	}
	return true
}

// --- audit helpers ---

func (s *Server) auditDenied(r *http.Request, actor, role, action, gameID, target string, params any, rid string) {
	if actor == "" {
		actor = "anonymous"
	}
	if role == "" {
		role = "none"
	}
	if params == nil {
		params = map[string]any{}
	}
	if m, ok := params.(map[string]any); ok {
		m["method"] = r.Method
		m["path"] = r.URL.Path
	}
	_ = s.audit.Write(context.Background(), audit.Entry{
		Actor:     actor,
		Role:      role,
		Action:    action,
		GameID:    gameID,
		Target:    target,
		Params:    params,
		Result:    "denied",
		Remote:    audit.RemoteHost(r),
		RequestID: rid,
	})
}

func (s *Server) auditOK(r *http.Request, p *principal, action, gameID, serverID, target string, params any) {
	role := "none"
	if gameID != "" {
		if er := s.grants.EffectiveRole(p.login, gameID); er != "" {
			role = er
		}
	} else if s.grants.IsGlobalOwner(p.login) {
		role = config.RoleOwner
	}
	_ = s.audit.Write(context.Background(), audit.Entry{
		Actor:     p.login,
		Role:      role,
		Action:    action,
		GameID:    gameID,
		ServerID:  serverID,
		Target:    target,
		Params:    params,
		Result:    "ok",
		Remote:    audit.RemoteHost(r),
		RequestID: requestIDFrom(r),
	})
}

// authorizeGame checks game existence and the required role. Unknown or
// unauthorised games return 404 (no existence leak); insufficient roles return
// 403. Denials are audited. It returns the effective role and true on success.
func (s *Server) authorizeGame(w http.ResponseWriter, r *http.Request, p *principal, gameID, minRole, action string) (string, bool) {
	rid := requestIDFrom(r)
	if !config.ValidGameID(gameID) {
		s.auditDenied(r, p.login, "none", action, "", gameID, map[string]any{"reason": "not_found"}, rid)
		writeError(w, http.StatusNotFound, "not_found")
		return "", false
	}
	role := s.grants.EffectiveRole(p.login, gameID)
	if role == "" {
		s.auditDenied(r, p.login, "none", action, gameID, gameID, map[string]any{"reason": "no_grant"}, rid)
		writeError(w, http.StatusNotFound, "not_found")
		return "", false
	}
	if _, err := s.st.GetGame(r.Context(), gameID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.auditDenied(r, p.login, role, action, gameID, gameID, map[string]any{"reason": "unknown_game"}, rid)
			writeError(w, http.StatusNotFound, "not_found")
			return "", false
		}
		s.logger.Error("get game", "err", err, "game_id", gameID)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return "", false
	}
	if config.RoleRank(role) < config.RoleRank(minRole) {
		s.auditDenied(r, p.login, role, action, gameID, gameID, map[string]any{"reason": "role", "required": minRole}, rid)
		writeError(w, http.StatusForbidden, "forbidden")
		return "", false
	}
	return role, true
}

// --- host health ---

// HostHealth is the local host snapshot shown on Overview.
type HostHealth struct {
	OK                bool    `json:"ok"`
	Load1             float64 `json:"load1"`
	Load5             float64 `json:"load5"`
	Load15            float64 `json:"load15"`
	MemTotalBytes     uint64  `json:"mem_total_bytes"`
	MemAvailableBytes uint64  `json:"mem_available_bytes"`
	MemUsedBytes      uint64  `json:"mem_used_bytes"`
	DiskTotalBytes    uint64  `json:"disk_total_bytes"`
	DiskFreeBytes     uint64  `json:"disk_free_bytes"`
}

func readHostHealth(dbPath string) HostHealth {
	var h HostHealth
	okLoad := readLoadAvg(&h)
	okMem := readMemInfo(&h)
	dir := "."
	if dbPath != "" {
		dir = filepath.Dir(dbPath)
	}
	okDisk := readDisk(dir, &h)
	h.OK = okLoad && okMem && okDisk
	return h
}

func readLoadAvg(h *HostHealth) bool {
	data, err := readProcFile("/proc/loadavg")
	if err != nil {
		return false
	}
	fields := strings.Fields(string(data))
	if len(fields) < 3 {
		return false
	}
	var vals [3]float64
	for i := 0; i < 3; i++ {
		if _, err := fmt.Sscanf(fields[i], "%f", &vals[i]); err != nil {
			return false
		}
	}
	h.Load1, h.Load5, h.Load15 = vals[0], vals[1], vals[2]
	return true
}

func readMemInfo(h *HostHealth) bool {
	data, err := readProcFile("/proc/meminfo")
	if err != nil {
		return false
	}
	var total, avail uint64
	var haveTotal, haveAvail bool
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		var v uint64
		if _, err := fmt.Sscanf(fields[1], "%d", &v); err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			total, haveTotal = v*1024, true
		case "MemAvailable:":
			avail, haveAvail = v*1024, true
		}
	}
	if !haveTotal || !haveAvail {
		return false
	}
	h.MemTotalBytes = total
	h.MemAvailableBytes = avail
	if total >= avail {
		h.MemUsedBytes = total - avail
	}
	return true
}

func readDisk(dir string, h *HostHealth) bool {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return false
	}
	bsize := uint64(st.Bsize)
	h.DiskTotalBytes = st.Blocks * bsize
	h.DiskFreeBytes = st.Bavail * bsize
	return true
}

// readProcFile is a variable for tests.
var readProcFile = func(name string) ([]byte, error) {
	return os.ReadFile(name)
}

// --- small utilities ---

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
