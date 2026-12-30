// Package ingest implements the public client telemetry endpoint
// POST /telemetry.
package ingest

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

// Defaults for the in-memory rate limiter and concurrency cap.
const (
	DefaultPerIPBurst      = 60
	DefaultPerIPRate       = 1.0
	DefaultPerInstallBurst = 60
	DefaultPerInstallRate  = 2.0
	DefaultMaxKeys         = 10000
	DefaultConcurrency     = 16
)

// Config configures the ingest server.
type Config struct {
	Store *store.Store
	// WebOrigins maps game_id to the exact origins allowed for CORS.
	WebOrigins map[string][]string
	Now        func() time.Time
	Logger     *slog.Logger
	// OnFeedback is called at most once per resolved server per batch when
	// new feedback rows were stored.
	OnFeedback func(gameID, serverID string)

	PerIPBurst      int
	PerIPRate       float64
	PerInstallBurst int
	PerInstallRate  float64
	MaxKeys         int
	Concurrency     int
}

// Server is the public ingest HTTP handler.
type Server struct {
	st         *store.Store
	origins    map[string]map[string]bool
	anyOrigins map[string]bool
	now        func() time.Time
	logger     *slog.Logger
	onFeedback func(gameID, serverID string)
	limiter    *limiter
	sem        chan struct{}
	ipBurst    float64
	ipRate     float64
	insBurst   float64
	insRate    float64
}

// New creates an ingest server.
func New(cfg Config) *Server {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.PerIPBurst <= 0 {
		cfg.PerIPBurst = DefaultPerIPBurst
	}
	if cfg.PerIPRate <= 0 {
		cfg.PerIPRate = DefaultPerIPRate
	}
	if cfg.PerInstallBurst <= 0 {
		cfg.PerInstallBurst = DefaultPerInstallBurst
	}
	if cfg.PerInstallRate <= 0 {
		cfg.PerInstallRate = DefaultPerInstallRate
	}
	if cfg.MaxKeys <= 0 {
		cfg.MaxKeys = DefaultMaxKeys
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = DefaultConcurrency
	}
	s := &Server{
		st:         cfg.Store,
		origins:    map[string]map[string]bool{},
		anyOrigins: map[string]bool{},
		now:        cfg.Now,
		logger:     cfg.Logger,
		onFeedback: cfg.OnFeedback,
		limiter:    newLimiter(cfg.MaxKeys),
		sem:        make(chan struct{}, cfg.Concurrency),
		ipBurst:    float64(cfg.PerIPBurst),
		ipRate:     cfg.PerIPRate,
		insBurst:   float64(cfg.PerInstallBurst),
		insRate:    cfg.PerInstallRate,
	}
	for game, list := range cfg.WebOrigins {
		for _, origin := range list {
			origin = strings.TrimSpace(origin)
			if origin == "" {
				continue
			}
			if s.origins[game] == nil {
				s.origins[game] = map[string]bool{}
			}
			s.origins[game][origin] = true
			s.anyOrigins[origin] = true
		}
	}
	return s
}

// Handler returns the HTTP handler for the ingest listener.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.serveHTTP)
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/telemetry" {
		http.NotFound(w, r)
		return
	}
	origin := r.Header.Get("Origin")
	// Any configured web origin gets CORS headers on every response, including
	// early errors, so browser builds can act on 413/415/429 instead of seeing
	// an opaque network failure.
	if origin != "" && s.anyOrigins[origin] {
		setCORS(w, origin)
	}
	if r.Method == http.MethodOptions {
		if origin != "" && s.anyOrigins[origin] {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}

	// Per-IP rate limit before reading the body. Never store or log the IP.
	now := s.now()
	ipKey := "ip:" + clientIP(r)
	if ok, retry := s.limiter.allow(ipKey, now, s.ipBurst, s.ipRate); !ok {
		writeRateLimited(w, retry)
		return
	}

	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mt, "application/json") {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type")
		return
	}

	// Read the (bounded) body BEFORE taking the global concurrency slot so a
	// slow client cannot pin slots with a half-sent request.
	body, tooLarge, err := readLimited(r, MaxBodyBytes)
	if tooLarge {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_body")
		return
	}

	// Global concurrency cap.
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	default:
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusServiceUnavailable, "busy")
		return
	}
	top, err := decodeTopObject(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json")
		return
	}

	if _, isDelete := top["op"]; isDelete {
		s.handleDelete(w, r, top, origin, now)
		return
	}
	s.handleBatch(w, r, top, origin, now)
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request, top map[string]json.RawMessage, origin string, now time.Time) {
	if code := validateExact(top, []string{"schema", "op", "game_id", "install_id"}, nil); code != "" {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	schema, code := reqInt(top, "schema")
	if code != "" || schema != 1 {
		writeError(w, http.StatusBadRequest, "unsupported_schema")
		return
	}
	op, _ := reqString(top, "op", MaxStringBytes)
	if op != "delete_install" {
		writeError(w, http.StatusBadRequest, "unknown_op")
		return
	}
	gameID, code := reqString(top, "game_id", MaxStringBytes)
	if code != "" || !validGameID(gameID) {
		writeError(w, http.StatusBadRequest, "invalid_game_id")
		return
	}
	installID, code := reqString(top, "install_id", MaxStringBytes)
	if code != "" || !hex32Re.MatchString(installID) {
		writeError(w, http.StatusBadRequest, "invalid_install_id")
		return
	}
	game, err := s.st.GetGame(r.Context(), gameID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusBadRequest, "unknown_game")
			return
		}
		s.internalError(w, err)
		return
	}
	applyCORSGame(w, origin, s.origins[gameID])
	if ok, retry := s.limiter.allow("install:"+installID, now, s.insBurst, s.insRate); !ok {
		writeRateLimited(w, retry)
		return
	}
	m := s.loadManifest(r.Context(), game)
	persistent := m != nil && m.PlayerIdentity == "persistent"
	if err := s.st.DeleteInstall(r.Context(), gameID, installID, persistent); err != nil {
		s.internalError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true})
}

func (s *Server) handleBatch(w http.ResponseWriter, r *http.Request, top map[string]json.RawMessage, origin string, now time.Time) {
	if code := validateExact(top, []string{"schema", "game_id", "sent_at", "records"}, nil); code != "" {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	schema, code := reqInt(top, "schema")
	if code != "" || schema != 1 {
		writeError(w, http.StatusBadRequest, "unsupported_schema")
		return
	}
	gameID, code := reqString(top, "game_id", MaxStringBytes)
	if code != "" || !validGameID(gameID) {
		writeError(w, http.StatusBadRequest, "invalid_game_id")
		return
	}
	if _, code := reqInt(top, "sent_at"); code != "" {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	var rawRecords []json.RawMessage
	if err := json.Unmarshal(top["records"], &rawRecords); err != nil || rawRecords == nil {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if len(rawRecords) > MaxBatchRecords {
		writeError(w, http.StatusBadRequest, "too_many_records")
		return
	}
	game, err := s.st.GetGame(r.Context(), gameID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusBadRequest, "unknown_game")
			return
		}
		s.internalError(w, err)
		return
	}
	applyCORSGame(w, origin, s.origins[gameID])

	// Per-install token buckets: one token per distinct install_id in the batch.
	seen := map[string]bool{}
	for _, raw := range rawRecords {
		if id := peekInstallID(raw); id != "" && !seen[id] {
			seen[id] = true
			if ok, retry := s.limiter.allow("install:"+id, now, s.insBurst, s.insRate); !ok {
				writeRateLimited(w, retry)
				return
			}
		}
	}

	m := s.loadManifest(r.Context(), game)
	forms := s.batchFormLookup(r.Context(), gameID)
	nowMS := now.UnixMilli()
	accepted := 0
	type rejection struct {
		Index int    `json:"index"`
		Code  string `json:"code"`
	}
	rejected := make([]rejection, 0)
	feedbackServers := map[string]bool{}
	notifyFeedback := func() {
		if s.onFeedback == nil {
			return
		}
		for serverID := range feedbackServers {
			s.onFeedback(gameID, serverID)
		}
	}
	for i, raw := range rawRecords {
		v, code, err := validateRecord(raw, gameID, m, nowMS, forms)
		if err != nil {
			notifyFeedback()
			s.internalError(w, err)
			return
		}
		if code != "" {
			rejected = append(rejected, rejection{Index: i, Code: code})
			continue
		}
		if v.Type == "feedback.submitted" {
			if ok, _ := s.limiter.allow("feedback:"+v.Ctx.InstallID, now, 20, 1.0/60.0); !ok {
				rejected = append(rejected, rejection{Index: i, Code: "feedback_limited"})
				continue
			}
		}
		newFeedback, serverID, err := s.storeRecord(r.Context(), game, m, v, nowMS)
		if newFeedback {
			feedbackServers[serverID] = true
		}
		if err != nil {
			notifyFeedback()
			s.internalError(w, err)
			return
		}
		accepted++
	}
	notifyFeedback()
	if len(rejected) > 0 {
		writeJSON(w, http.StatusOK, map[string]any{"accepted": accepted, "rejected": rejected})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": accepted})
}

func peekInstallID(raw json.RawMessage) string {
	obj, ok := decodeRawObject(raw)
	if !ok {
		return ""
	}
	ctxRaw, ok := obj["context"]
	if !ok {
		return ""
	}
	ctxObj, ok := decodeRawObject(ctxRaw)
	if !ok {
		return ""
	}
	rawID, ok := ctxObj["install_id"]
	if !ok {
		return ""
	}
	var id string
	if err := json.Unmarshal(rawID, &id); err != nil {
		return ""
	}
	if !hex32Re.MatchString(id) {
		return ""
	}
	return id
}

func (s *Server) loadManifest(ctx context.Context, game *store.Game) *manifest.Manifest {
	if game == nil || strings.TrimSpace(game.CurrentManifestHash) == "" {
		return nil
	}
	sm, err := s.st.GetManifest(ctx, game.GameID, game.CurrentManifestHash)
	if err != nil {
		return nil
	}
	m, err := manifest.Parse([]byte(sm.Body))
	if err != nil {
		return nil
	}
	return m
}

func (s *Server) internalError(w http.ResponseWriter, err error) {
	if s.logger != nil {
		s.logger.Error("ingest error", "err", err.Error())
	}
	writeError(w, http.StatusInternalServerError, "internal_error")
}

func validGameID(id string) bool {
	if len(id) < 2 || len(id) > 32 {
		return false
	}
	if id[0] < 'a' || id[0] > 'z' {
		return false
	}
	for i := 1; i < len(id); i++ {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return true
}

func clientIP(r *http.Request) string {
	peer := r.RemoteAddr
	host, _, err := net.SplitHostPort(peer)
	if err != nil {
		host = strings.Trim(peer, "[]")
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		// Trust the Caddy-supplied header only from loopback.
		if v := strings.TrimSpace(r.Header.Get("X-Peekaboo-Client-IP")); v != "" {
			if len(v) > 64 {
				v = v[:64]
			}
			return v
		}
	}
	return host
}

func readLimited(r *http.Request, max int64) ([]byte, bool, error) {
	if r.ContentLength > max {
		return nil, true, nil
	}
	lr := io.LimitReader(r.Body, max+1)
	body, err := io.ReadAll(lr)
	if err != nil {
		return nil, false, err
	}
	if int64(len(body)) > max {
		return nil, true, nil
	}
	return body, false, nil
}

func decodeTopObject(body []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	var m map[string]json.RawMessage
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, errors.New("body is not an object")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		if err == nil {
			return nil, errors.New("trailing data")
		}
		return nil, err
	}
	return m, nil
}

func setCORS(w http.ResponseWriter, origin string) {
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Add("Vary", "Origin")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	w.Header().Set("Access-Control-Allow-Methods", "POST")
}

func applyCORSGame(w http.ResponseWriter, origin string, allowed map[string]bool) {
	if origin != "" && allowed[origin] {
		setCORS(w, origin)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]any{"error": code})
}

func writeRateLimited(w http.ResponseWriter, retry time.Duration) {
	secs := int(retry.Seconds())
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	writeError(w, http.StatusTooManyRequests, "rate_limited")
}

// ---------------------------------------------------------------------------
// Bounded LRU token bucket limiter (in-memory only).

type bucket struct {
	tokens float64
	last   time.Time
}

type limiter struct {
	mu    sync.Mutex
	max   int
	ll    *list.List
	byKey map[string]*list.Element
}

type lruEntry struct {
	key string
	b   *bucket
}

func newLimiter(max int) *limiter {
	return &limiter{max: max, ll: list.New(), byKey: map[string]*list.Element{}}
}

// allow consumes one token for key. When the bucket is empty it returns the
// wait until the next token.
func (l *limiter) allow(key string, now time.Time, burst, ratePerSec float64) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var b *bucket
	if el, ok := l.byKey[key]; ok {
		l.ll.MoveToFront(el)
		b = el.Value.(*lruEntry).b
		elapsed := now.Sub(b.last).Seconds()
		if elapsed > 0 {
			b.tokens += elapsed * ratePerSec
			if b.tokens > burst {
				b.tokens = burst
			}
			b.last = now
		}
	} else {
		b = &bucket{tokens: burst, last: now}
		el := l.ll.PushFront(&lruEntry{key: key, b: b})
		l.byKey[key] = el
		for l.ll.Len() > l.max {
			back := l.ll.Back()
			if back == nil {
				break
			}
			ent := back.Value.(*lruEntry)
			delete(l.byKey, ent.key)
			l.ll.Remove(back)
		}
	}
	if b.tokens >= 1 {
		b.tokens -= 1
		return true, 0
	}
	need := (1 - b.tokens) / ratePerSec
	if need < 0 {
		need = 0
	}
	return false, time.Duration(need * float64(time.Second))
}
