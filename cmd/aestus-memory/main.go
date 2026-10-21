// Command aestus-memory exposes the provider-independent Aestus memory
// runtime as a small local HTTP sidecar. The sidecar owns the single writer
// Store process; clients only exchange JSON and never reimplement recall or
// lifecycle policy.
package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yurika0211/aestus/memory"
	"github.com/yurika0211/aestus/memory/shortterm"
)

type server struct {
	durable *memory.Store
	short   *memory.SessionShortTermStore
	mid     *memory.MidTermStore
	token   string
}

func newServer(durableDir, midtermDir, token string) (*server, error) {
	store, err := memory.NewStore(durableDir)
	if err != nil {
		return nil, err
	}
	mid, err := memory.NewMidTermStore(midtermDir, 100)
	if err != nil {
		return nil, err
	}
	return &server{durable: store, short: memory.NewSessionShortTermStore(10), mid: mid, token: token}, nil
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.health)
	mux.Handle("/v1/recall", s.guard(s.recall))
	mux.Handle("/v1/remember", s.guard(s.remember))
	mux.Handle("/v1/forget", s.guard(s.forget))
	mux.Handle("/v1/turn", s.guard(s.turn))
	mux.Handle("/v1/maintenance", s.guard(s.maintenance))
	return logging(mux)
}

// guard requires POST and, when a token is configured, a matching bearer token.
func (s *server) guard(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("method %s not allowed", r.Method))
			return
		}
		if s.token != "" {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
				writeError(w, http.StatusUnauthorized, errors.New("invalid token"))
				return
			}
		}
		next(w, r)
	})
}

// scope identifies the host-authorized owner of a private note. The host, not
// the model, supplies it.
type scope struct {
	Environment string `json:"environment"`
	TenantID    string `json:"tenant_id"`
	UserID      string `json:"user_id"`
	RoleID      string `json:"role_id"`
}

func (s scope) tags() []string {
	var tags []string
	for _, item := range [][2]string{
		{"environment", s.Environment}, {"tenant", s.TenantID},
		{"user", s.UserID}, {"role", s.RoleID},
	} {
		if value := strings.TrimSpace(item[1]); value != "" {
			tags = append(tags, "scope:"+item[0]+":"+value)
		}
	}
	return tags
}

func (s scope) empty() bool { return len(s.tags()) == 0 }

// namespace keys per-user conversation state so identical session ids from
// different tenants or users never share a buffer.
func (s scope) namespace(session string) string {
	return strings.Join([]string{s.TenantID, s.UserID, session}, "/")
}

func (s scope) owner() string { return s.TenantID + "/" + s.UserID }

const (
	visibilityShared  = "shared"
	visibilityPrivate = "private"
)

func tagSet(tags []string) map[string]bool {
	set := make(map[string]bool, len(tags))
	for _, tag := range tags {
		set[strings.ToLower(strings.TrimSpace(tag))] = true
	}
	return set
}

func hasScopeTag(set map[string]bool) bool {
	for tag := range set {
		if strings.HasPrefix(tag, "scope:") && tag != "scope:global" {
			return true
		}
	}
	return false
}

// visibilityFilter decides which notes a request may see.
//
//	shared:  notes with no private scope tag, or scope:global
//	private: notes carrying every one of the caller's scope tags
//
// Private mode with an empty scope matches nothing, so a missing owner can
// never widen into somebody else's notes.
func visibilityFilter(visibility string, who scope) func(memory.Entry) bool {
	wanted := who.tags()
	return func(entry memory.Entry) bool {
		set := tagSet(entry.Tags)
		if visibility == visibilityPrivate {
			if len(wanted) == 0 {
				return false
			}
			for _, tag := range wanted {
				if !set[strings.ToLower(tag)] {
					return false
				}
			}
			return true
		}
		return set["scope:global"] || !hasScopeTag(set)
	}
}

func normalizeVisibility(value string) string {
	if strings.ToLower(strings.TrimSpace(value)) == visibilityPrivate {
		return visibilityPrivate
	}
	return visibilityShared
}

func listFilter(base func(memory.Entry) bool, required, excluded, categories, excludedCategories []string) func(memory.Entry) bool {
	wantTags, banTags := tagSet(required), tagSet(excluded)
	wantCats, banCats := tagSet(categories), tagSet(excludedCategories)
	return func(entry memory.Entry) bool {
		if !base(entry) {
			return false
		}
		set := tagSet(entry.Tags)
		for tag := range wantTags {
			if !set[tag] {
				return false
			}
		}
		for tag := range banTags {
			if set[tag] {
				return false
			}
		}
		category := strings.ToLower(strings.TrimSpace(entry.Category))
		if len(wantCats) > 0 && !wantCats[category] {
			return false
		}
		return !banCats[category]
	}
}

type recallRequest struct {
	Query             string       `json:"query"`
	Scope             scope        `json:"scope"`
	Visibility        string       `json:"visibility"`
	Session           string       `json:"session_id"`
	Limit             int          `json:"limit"`
	Categories        []string     `json:"categories"`
	ExcludeCategories []string     `json:"exclude_categories"`
	RequiredTags      []string     `json:"required_tags"`
	ExcludeTags       []string     `json:"exclude_tags"`
	Tier              *memory.Tier `json:"tier"`
	IncludeGraph      bool         `json:"include_graph"`
	GraphDepth        int          `json:"graph_depth"`
	Explain           bool         `json:"explain"`
	SkipAccessStats   bool         `json:"skip_access_stats"`
	AsOf              *time.Time   `json:"as_of"`
}

type recallResponse struct {
	Results        []memory.SearchResult   `json:"results"`
	Route          *memory.RouteAnalysis   `json:"route,omitempty"`
	ShortTerm      []shortterm.Message     `json:"short_term,omitempty"`
	SessionSummary string                  `json:"session_summary,omitempty"`
	MidTerm        []memory.SessionSummary `json:"mid_term,omitempty"`
}

func (s *server) recall(w http.ResponseWriter, r *http.Request) {
	var req recallRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	response := recallResponse{Results: []memory.SearchResult{}}
	if strings.TrimSpace(req.Query) == "" {
		writeJSON(w, http.StatusOK, response)
		return
	}
	filter := listFilter(visibilityFilter(normalizeVisibility(req.Visibility), req.Scope),
		req.RequiredTags, req.ExcludeTags, req.Categories, req.ExcludeCategories)
	options := memory.SearchOptions{
		EntryFilter: filter, Limit: req.Limit, Tier: req.Tier,
		IncludeGraph: req.IncludeGraph, GraphDepth: req.GraphDepth,
		Explain: req.Explain, SkipAccessStats: req.SkipAccessStats,
	}
	if req.AsOf != nil {
		options.AsOf = req.AsOf.UTC()
	}
	results, err := s.durable.Recall(r.Context(), memory.RecallRequest{Query: req.Query, Options: options})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if results != nil {
		response.Results = results
	}
	route := s.durable.RouteWithOptions(req.Query, memory.RouteOptions{EntryFilter: filter})
	response.Route = &route
	// Conversation state is private to the caller; never expose it without an owner.
	if !req.Scope.empty() {
		if session := strings.TrimSpace(req.Session); session != "" {
			key := req.Scope.namespace(session)
			response.ShortTerm = s.short.GetContext(key)
			if buffer, ok := s.short.Get(key); ok {
				response.SessionSummary = buffer.Summary()
			}
		}
		for _, summary := range s.mid.SearchSummaries(req.Query, 6) {
			if summary.UserID == req.Scope.owner() {
				response.MidTerm = append(response.MidTerm, summary)
			}
		}
		if len(response.MidTerm) > 3 {
			response.MidTerm = response.MidTerm[:3]
		}
	}
	writeJSON(w, http.StatusOK, response)
}

type rememberRequest struct {
	Content    string           `json:"content"`
	Category   string           `json:"category"`
	Tier       string           `json:"tier"`
	Importance float64          `json:"importance"`
	Mode       memory.WriteMode `json:"mode"`
	Scope      scope            `json:"scope"`
	Visibility string           `json:"visibility"`
	Tags       []string         `json:"tags"`
	Links      []string         `json:"links"`
	Aliases    []string         `json:"aliases"`
	StateKey   string           `json:"state_key"`
	StateValue string           `json:"state_value"`
	Confidence float64          `json:"confidence"`
	Supersedes []string         `json:"supersedes"`
	ExpiresAt  *time.Time       `json:"expires_at"`
}

func parseTier(value string) memory.Tier {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "short":
		return memory.TierShort
	case "long":
		return memory.TierLong
	default:
		return memory.TierMedium
	}
}

func (s *server) remember(w http.ResponseWriter, r *http.Request) {
	var req rememberRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	visibility := normalizeVisibility(req.Visibility)
	tags := append([]string(nil), req.Tags...)
	for _, tag := range tags {
		// A caller-supplied scope tag would forge or hide a private note;
		// ownership comes only from the scope field.
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(tag)), "scope:") {
			writeError(w, http.StatusBadRequest, errors.New("scope tags are derived from scope, not supplied"))
			return
		}
	}
	if visibility == visibilityPrivate {
		if req.Scope.empty() {
			writeError(w, http.StatusBadRequest, errors.New("private notes require a scope"))
			return
		}
		tags = append(tags, req.Scope.tags()...)
	}
	options := memory.SaveOptions{
		Tags: tags, Links: req.Links, Aliases: req.Aliases,
		StateKey: req.StateKey, StateValue: req.StateValue,
		Confidence: req.Confidence, Supersedes: req.Supersedes, ExpiresAt: req.ExpiresAt,
	}
	result, err := s.durable.Remember(r.Context(), memory.RememberRequest{
		Content: req.Content, Category: req.Category, Tier: parseTier(req.Tier),
		Importance: req.Importance, Options: options, Mode: req.Mode,
		EntryFilter: visibilityFilter(visibility, req.Scope),
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

type forgetRequest struct {
	ID    string `json:"id"`
	Scope scope  `json:"scope"`
}

// forget deletes one private note, and only for the scope that owns it.
func (s *server) forget(w http.ResponseWriter, r *http.Request) {
	var req forgetRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	entry, err := s.durable.Get(strings.TrimSpace(req.ID))
	if err != nil || entry == nil || !visibilityFilter(visibilityPrivate, req.Scope)(*entry) {
		writeJSON(w, http.StatusOK, map[string]any{"forgotten": false})
		return
	}
	if err := s.durable.Delete(entry.ID); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"forgotten": true})
}

type turnRequest struct {
	SessionID  string              `json:"session_id"`
	Scope      scope               `json:"scope"`
	Messages   []shortterm.Message `json:"messages"`
	SessionEnd bool                `json:"session_end"`
}

func (s *server) turn(w http.ResponseWriter, r *http.Request) {
	var req turnRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(req.SessionID) == "" || req.Scope.empty() {
		writeError(w, http.StatusBadRequest, errors.New("session_id and scope are required"))
		return
	}
	key := req.Scope.namespace(req.SessionID)
	for _, msg := range req.Messages {
		if strings.TrimSpace(msg.Content) != "" {
			s.short.Add(key, msg.Role, msg.Content)
		}
	}
	event := s.durable.RecordTurn(key)
	if req.SessionEnd || event.RunSummarize {
		if buffer, ok := s.short.Get(key); ok {
			turns := make([]memory.ConversationTurn, 0, len(buffer.GetContext()))
			for _, msg := range buffer.GetContext() {
				turns = append(turns, memory.ConversationTurn{Role: msg.Role, Content: msg.Content})
			}
			if summary := memory.GenerateSessionSummary(key, req.Scope.owner(), turns); summary != nil {
				if err := s.mid.SaveSessionSummary(summary); err != nil {
					writeError(w, http.StatusInternalServerError, err)
					return
				}
			}
		}
	}
	maintenance := map[string]any{"event": event}
	if event.RunExpire {
		maintenance["expired"] = s.durable.Expire()
	}
	if event.RunDecay {
		maintenance["decayed"] = s.durable.Decay(0.05)
	}
	writeJSON(w, http.StatusOK, maintenance)
}

type maintenanceRequest struct {
	Action          string                `json:"action"`
	IDs             []string              `json:"ids"`
	ID              string                `json:"id"`
	Threshold       float64               `json:"threshold"`
	Summary         string                `json:"summary"`
	Category        string                `json:"category"`
	KeepRecent      int                   `json:"keep_recent"`
	MaxSummaryRunes int                   `json:"max_summary_runes"`
	Hygiene         memory.HygieneOptions `json:"hygiene"`
}

func (s *server) maintenance(w http.ResponseWriter, r *http.Request) {
	var req maintenanceRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	var result any
	var err error
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "expire":
		result = s.durable.Expire()
	case "decay":
		result = s.durable.Decay(req.Threshold)
	case "dedup":
		result = s.durable.Dedup()
	case "promote":
		err = s.durable.Promote(req.ID)
	case "delete":
		err = s.durable.Delete(req.ID)
	case "summarize":
		err = s.durable.Summarize(req.IDs, req.Summary, req.Category)
	case "compact":
		result, err = s.durable.CompactShortTerm(r.Context(), memory.CompactionOptions{KeepRecent: req.KeepRecent, MaxSummaryRunes: req.MaxSummaryRunes})
	case "hygiene":
		result = s.durable.AuditHygiene(req.Hygiene)
	case "quarantine":
		result, err = s.durable.QuarantineDirty(req.Hygiene)
	case "delete_dirty":
		result, err = s.durable.DeleteDirty(req.Hygiene)
	case "restore_hygiene":
		result, err = s.durable.RestoreHygiene(req.Hygiene)
	case "stats":
		result = s.durable.Stats()
	default:
		err = fmt.Errorf("unknown maintenance action %q", req.Action)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "count": s.durable.Count()})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	decoder.DisallowUnknownFields()
	return decoder.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]any{"error": err.Error()})
}

func logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		next.ServeHTTP(w, r)
		log.Printf("method=%s path=%s elapsed=%s", r.Method, r.URL.Path, time.Since(started))
	})
}

func main() {
	durableDir := os.Getenv("AESTUS_MEMORY_DIR")
	if durableDir == "" {
		durableDir = ".aestus/vault"
	}
	midtermDir := os.Getenv("AESTUS_MIDTERM_DIR")
	if midtermDir == "" {
		midtermDir = filepath.Join(durableDir, "30_Sessions")
	}
	addr := os.Getenv("AESTUS_MEMORY_ADDR")
	if addr == "" {
		addr = "127.0.0.1:18787"
	}
	h, err := newServer(durableDir, midtermDir, os.Getenv("AESTUS_MEMORY_TOKEN"))
	if err != nil {
		log.Fatal(err)
	}
	httpServer := &http.Server{Addr: addr, Handler: h.routes(), ReadHeaderTimeout: 2 * time.Second}
	log.Printf("aestus-memory listening on %s durable=%s midterm=%s", addr, durableDir, midtermDir)
	log.Fatal(httpServer.ListenAndServe())
}
