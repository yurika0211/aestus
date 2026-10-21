package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yurika0211/aestus/memory"
)

type recalled struct {
	Results []memory.SearchResult `json:"results"`
	MidTerm []memory.SessionSummary
}

func newTestServer(t *testing.T, token string) http.Handler {
	t.Helper()
	dir := t.TempDir()
	s, err := newServer(dir, dir+"/30_Sessions", token)
	if err != nil {
		t.Fatal(err)
	}
	return s.routes()
}

func post(t *testing.T, h http.Handler, path string, body any, auth string) (int, []byte) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func alice() map[string]string {
	return map[string]string{"environment": "dev", "tenant_id": "t1", "user_id": "alice", "role_id": "r1"}
}

func bob() map[string]string {
	return map[string]string{"environment": "dev", "tenant_id": "t1", "user_id": "bob", "role_id": "r1"}
}

func recallIDs(t *testing.T, h http.Handler, body map[string]any) []string {
	t.Helper()
	code, raw := post(t, h, "/v1/recall", body, "")
	if code != http.StatusOK {
		t.Fatalf("recall status %d: %s", code, raw)
	}
	var out recalled
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(out.Results))
	for _, r := range out.Results {
		ids = append(ids, r.Entry.Content)
	}
	return ids
}

func TestPrivateNotesNeverLeakToSharedOrOtherUsers(t *testing.T) {
	h := newTestServer(t, "")
	for _, req := range []map[string]any{
		{"content": "alice prefers quiet window seats", "category": "preference", "visibility": "private", "scope": alice()},
		{"content": "hotel check in desk opens at noon", "category": "fact", "visibility": "shared", "tags": []string{"main-shared"}},
	} {
		if code, raw := post(t, h, "/v1/remember", req, ""); code != http.StatusOK {
			t.Fatalf("remember %d: %s", code, raw)
		}
	}

	if got := recallIDs(t, h, map[string]any{"query": "quiet window seats", "visibility": "shared"}); len(got) != 0 {
		t.Fatalf("shared recall must not see private notes: %v", got)
	}
	if got := recallIDs(t, h, map[string]any{"query": "quiet window seats", "visibility": "private", "scope": bob()}); len(got) != 0 {
		t.Fatalf("other user must not see alice's note: %v", got)
	}
	if got := recallIDs(t, h, map[string]any{"query": "quiet window seats", "visibility": "private"}); len(got) != 0 {
		t.Fatalf("private recall without scope must be empty: %v", got)
	}
	if got := recallIDs(t, h, map[string]any{"query": "quiet window seats", "visibility": "private", "scope": alice()}); len(got) != 1 {
		t.Fatalf("owner must see own note, got %v", got)
	}
	got := recallIDs(t, h, map[string]any{"query": "hotel check in desk", "required_tags": []string{"main-shared"}})
	if len(got) != 1 {
		t.Fatalf("shared note should be recalled, got %v", got)
	}
}

func TestRememberRejectsForgedScopeAndMissingOwner(t *testing.T) {
	h := newTestServer(t, "")
	code, _ := post(t, h, "/v1/remember", map[string]any{
		"content": "forged", "category": "fact", "visibility": "shared", "tags": []string{"scope:user:alice"},
	}, "")
	if code != http.StatusBadRequest {
		t.Fatalf("forged scope tag accepted, status %d", code)
	}
	code, _ = post(t, h, "/v1/remember", map[string]any{
		"content": "no owner", "category": "preference", "visibility": "private",
	}, "")
	if code != http.StatusBadRequest {
		t.Fatalf("private note without scope accepted, status %d", code)
	}
}

func TestCategoryFiltersAndStateUpsert(t *testing.T) {
	h := newTestServer(t, "")
	for _, content := range []string{"budget is 350 per night", "budget is 400 per night"} {
		code, raw := post(t, h, "/v1/remember", map[string]any{
			"content": content, "category": "preference", "visibility": "private", "scope": alice(),
			"mode": "upsert_state", "state_key": "hotel.budget", "state_value": content,
		}, "")
		if code != http.StatusOK {
			t.Fatalf("remember %d: %s", code, raw)
		}
	}
	got := recallIDs(t, h, map[string]any{
		"query": "budget per night", "visibility": "private", "scope": alice(), "categories": []string{"preference"},
	})
	if len(got) != 1 || got[0] != "budget is 400 per night" {
		t.Fatalf("expected only the current state, got %v", got)
	}
	got = recallIDs(t, h, map[string]any{
		"query": "budget per night", "visibility": "private", "scope": alice(), "exclude_categories": []string{"preference"},
	})
	if len(got) != 0 {
		t.Fatalf("excluded category returned: %v", got)
	}
}

func TestTurnIsNamespacedPerUser(t *testing.T) {
	h := newTestServer(t, "")
	code, raw := post(t, h, "/v1/turn", map[string]any{
		"session_id": "s1", "scope": alice(),
		"messages": []map[string]string{{"role": "user", "content": "plan a trip to Hangzhou"}},
	}, "")
	if code != http.StatusOK {
		t.Fatalf("turn %d: %s", code, raw)
	}
	read := func(who map[string]string) int {
		_, raw := post(t, h, "/v1/recall", map[string]any{"query": "trip", "session_id": "s1", "scope": who}, "")
		var out struct {
			ShortTerm []struct{ Content string } `json:"short_term"`
		}
		_ = json.Unmarshal(raw, &out)
		return len(out.ShortTerm)
	}
	if read(alice()) != 1 {
		t.Fatal("alice should see her own short-term turn")
	}
	if read(bob()) != 0 {
		t.Fatal("bob must not see alice's session buffer")
	}
	if code, _ = post(t, h, "/v1/turn", map[string]any{"session_id": "s1"}, ""); code != http.StatusBadRequest {
		t.Fatalf("turn without scope accepted, status %d", code)
	}
}

func TestBearerTokenAndMethod(t *testing.T) {
	h := newTestServer(t, "secret")
	if code, _ := post(t, h, "/v1/recall", map[string]any{"query": "x"}, ""); code != http.StatusUnauthorized {
		t.Fatalf("missing token status %d", code)
	}
	if code, _ := post(t, h, "/v1/recall", map[string]any{"query": "x"}, "Bearer secret"); code != http.StatusOK {
		t.Fatalf("valid token status %d", code)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/recall", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("healthz status %d", rec.Code)
	}
}

func TestForgetRequiresOwnership(t *testing.T) {
	h := newTestServer(t, "")
	code, raw := post(t, h, "/v1/remember", map[string]any{
		"content": "alice home city is Ningbo", "category": "preference", "visibility": "private", "scope": alice(),
	}, "")
	if code != http.StatusOK {
		t.Fatalf("remember %d: %s", code, raw)
	}
	var saved struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &saved)
	forgotten := func(who map[string]string) bool {
		_, raw := post(t, h, "/v1/forget", map[string]any{"id": saved.ID, "scope": who}, "")
		var out struct {
			Forgotten bool `json:"forgotten"`
		}
		_ = json.Unmarshal(raw, &out)
		return out.Forgotten
	}
	if forgotten(bob()) {
		t.Fatal("bob must not delete alice's note")
	}
	if !forgotten(alice()) {
		t.Fatal("owner should delete own note")
	}
	if got := recallIDs(t, h, map[string]any{"query": "home city Ningbo", "visibility": "private", "scope": alice()}); len(got) != 0 {
		t.Fatalf("forgotten note still recalled: %v", got)
	}
}
