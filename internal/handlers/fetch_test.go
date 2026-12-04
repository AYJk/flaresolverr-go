package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBuildFetchHeaders(t *testing.T) {
	tests := []struct {
		name       string
		variant    any
		rawHeaders any
		wantOK     bool
		wantAccept string
		wantRSC    string
	}{
		{
			name:       "default html",
			wantOK:     true,
			wantAccept: "text/html,application/xhtml+xml",
		},
		{
			name:       "explicit html variant",
			variant:    "html",
			wantOK:     true,
			wantAccept: "text/html,application/xhtml+xml",
		},
		{
			name:       "explicit rsc variant",
			variant:    "rsc",
			wantOK:     true,
			wantAccept: "text/x-component",
			wantRSC:    "1",
		},
		{
			name:       "rsc header without variant infers accept",
			rawHeaders: map[string]any{"rsc": "1"},
			wantOK:     true,
			wantAccept: "text/x-component",
			wantRSC:    "1",
		},
		{
			name:       "rsc variant with explicit headers",
			variant:    "rsc",
			rawHeaders: map[string]any{"RSC": "1", "Accept": "text/x-component"},
			wantOK:     true,
			wantAccept: "text/x-component",
			wantRSC:    "1",
		},
		{
			name:    "invalid variant",
			variant: "json",
			wantOK:  false,
		},
		{
			name:    "non-string variant",
			variant: 123,
			wantOK:  false,
		},
		{
			name:       "disallowed header",
			rawHeaders: map[string]any{"Authorization": "Bearer secret"},
			wantOK:     false,
		},
		{
			name:       "invalid RSC value",
			rawHeaders: map[string]any{"RSC": "2"},
			wantOK:     false,
		},
		{
			name:       "CRLF injection blocked",
			rawHeaders: map[string]any{"Accept": "text/html\r\nX-Injected: 1"},
			wantOK:     false,
		},
		{
			name:       "non-object headers rejected",
			rawHeaders: []any{"bad"},
			wantOK:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := buildFetchHeaders(tt.variant, tt.rawHeaders)
			if ok != tt.wantOK {
				t.Fatalf("buildFetchHeaders() ok = %v, want %v (got=%v)", ok, tt.wantOK, got)
			}
			if !ok {
				return
			}
			if got["Accept"] != tt.wantAccept {
				t.Errorf("Accept = %q, want %q", got["Accept"], tt.wantAccept)
			}
			if got["RSC"] != tt.wantRSC {
				t.Errorf("RSC = %q, want %q", got["RSC"], tt.wantRSC)
			}
		})
	}
}

func TestFetchEndpointValidationAndMissingSession(t *testing.T) {
	h := mockHandler()
	defer h.sessions.Close()

	// GET should be rejected with 405
	req := httptest.NewRequest(http.MethodGet, "/fetch", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /fetch status = %d, want 405", w.Code)
	}

	// Disallowed URL -> 400 invalid_fetch_request
	body, _ := json.Marshal(map[string]any{
		"session": "arena-flare-0123456789abcdef",
		"url":     "https://example.com/",
	})
	req = httptest.NewRequest(http.MethodPost, "/fetch", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("invalid URL status = %d, want 400", w.Code)
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp["error"] != "invalid_fetch_request" {
		t.Errorf("error = %v, want invalid_fetch_request", resp["error"])
	}

	// Valid URL, missing session -> 404 session_not_found
	body, _ = json.Marshal(map[string]any{
		"session": "arena-flare-0123456789abcdef",
		"url":     "https://arena.ai/leaderboard/chat/text?rankBy=labs&scoring=raw",
		"variant": "rsc",
		"headers": map[string]string{"RSC": "1", "Accept": "text/x-component"},
	})
	req = httptest.NewRequest(http.MethodPost, "/fetch", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("missing session status = %d, want 404 (body=%s)", w.Code, w.Body.String())
	}
	resp = nil
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp["error"] != "session_not_found" {
		t.Errorf("error = %v, want session_not_found", resp["error"])
	}
}
