package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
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

func TestParseExtractFlag(t *testing.T) {
	tests := []struct {
		name    string
		in      any
		wantVal bool
		wantOK  bool
	}{
		{name: "nil defaults true", in: nil, wantVal: true, wantOK: true},
		{name: "bool true", in: true, wantVal: true, wantOK: true},
		{name: "bool false", in: false, wantVal: false, wantOK: true},
		{name: "leaderboard string", in: "leaderboard", wantVal: true, wantOK: true},
		{name: "invalid string", in: "raw", wantOK: false},
		{name: "invalid number", in: 1, wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseExtractFlag(tt.in)
			if ok != tt.wantOK || got != tt.wantVal {
				t.Errorf("parseExtractFlag(%v) = (%v, %v), want (%v, %v)", tt.in, got, ok, tt.wantVal, tt.wantOK)
			}
		})
	}
}

func TestFetchEndpointValidationAndMissingSession(t *testing.T) {
	h := mockHandler()
	defer func() { _ = h.sessions.Close() }()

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

	// Invalid extract mode -> 400 invalid_fetch_request
	body, _ = json.Marshal(map[string]any{
		"session": "arena-flare-0123456789abcdef",
		"url":     "https://arena.ai/leaderboard/chat/text?rankBy=labs&scoring=raw",
		"extract": "unsupported",
	})
	req = httptest.NewRequest(http.MethodPost, "/fetch", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("invalid extract status = %d, want 400", w.Code)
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

func TestInPageFetchV8LeaderboardExtractionAndFallbacks(t *testing.T) {
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; skipping V8 JS extraction unit test")
	}

	canonicalURL := "https://arena.ai/leaderboard/text/overall-no-style-control?rankBy=labs"
	heavyBloatedField := strings.Repeat("bloated-metadata-", 200)
	sampleLeaderboard := fmt.Sprintf(
		`{"entries":[`+
			`{"rank":1,"rankStyleControl":2,"rankUpper":1,"rankLower":1,"modelKey":"xiaomi-m1","modelDisplayName":"Xiaomi M1","rating":1412.5,"ratingUpper":1420.1,"ratingLower":1405.0,"votes":52000,"modelOrganization":"Xiaomi","isDay1":false,"extraDescription":%q},`+
			`{"rank":2,"rankUpper":2,"rankLower":3,"modelKey":"qwen-3-max","modelDisplayName":"Qwen 3 Max","rating":1398.2,"ratingUpper":1404.0,"ratingLower":1392.0,"votes":88000,"modelOrganization":"Alibaba","isDay1":true,"extraDescription":%q}`+
			`],"voteCutoffISOString":"2026-12-16T00:00:00.000Z","totalVotes":9483819,"totalModels":2}`,
		heavyBloatedField, heavyBloatedField,
	)

	rscPayload := `0:["$","div",null,{"children":"header"}]` + "\n" +
		`a:["$","$L12",null,{"initialState":{"leaderboard":` + sampleLeaderboard + `,"other":"ignored"}}]` + "\n"

	chunkA, _ := json.Marshal(`12:["$","$L1",null,{"data":{"leader`)
	chunkB, _ := json.Marshal(`board":` + sampleLeaderboard + `}}]`)
	multiChunkHTML := `<!doctype html><html><body>` +
		`<script>self.__next_f=self.__next_f||[];self.__next_f.push([1,` + string(chunkA) + `])</script>` +
		`<script>self.__next_f.push([1,` + string(chunkB) + `])</script>` +
		`</body></html>`

	singleChunk, _ := json.Marshal(`9:["$","$L1",null,{"leaderboard":` + sampleLeaderboard + `}]`)
	singleChunkHTML := `<!doctype html><html><body><script>self.__next_f.push([1,` + string(singleChunk) + `])</script></body></html>`

	mismatchLeaderboard := strings.Replace(sampleLeaderboard, `"totalModels":2`, `"totalModels":3`, 1)
	mismatchRSC := `a:{"leaderboard":` + mismatchLeaderboard + `}`

	harness := fmt.Sprintf(`
const fn = %s;
const cases = %s;

(async () => {
	const out = {};
	for (const [name, c] of Object.entries(cases)) {
		globalThis.fetch = async (reqUrl) => ({
			status: c.status,
			url: c.respUrl || reqUrl,
			headers: new Map(Object.entries(c.respHeaders || {})),
			text: async () => c.body,
		});
		out[name] = await fn(c.url, c.reqHeaders || {}, c.maxChars || 4194304, c.extract);
	}
	process.stdout.write(JSON.stringify(out));
})();
`, inPageFetchJS, mustJSON(t, map[string]any{
		"rsc_ok": map[string]any{
			"url":         canonicalURL,
			"status":      200,
			"respHeaders": map[string]string{"content-type": "text/x-component", "age": "7"},
			"body":        rscPayload,
			"extract":     true,
		},
		"html_single_ok": map[string]any{
			"url":         canonicalURL,
			"status":      200,
			"respHeaders": map[string]string{"content-type": "text/html; charset=utf-8"},
			"body":        singleChunkHTML,
			"extract":     true,
		},
		"html_multichunk_ok": map[string]any{
			"url":         canonicalURL,
			"status":      200,
			"respHeaders": map[string]string{"content-type": "text/html"},
			"body":        multiChunkHTML,
			"extract":     true,
		},
		"cf_challenge_fallback": map[string]any{
			"url":         canonicalURL,
			"status":      200,
			"respHeaders": map[string]string{"cf-mitigated": "challenge"},
			"body":        rscPayload,
			"extract":     true,
		},
		"non_200_fallback": map[string]any{
			"url":     canonicalURL,
			"status":  403,
			"body":    "<html>Access denied</html>",
			"extract": true,
		},
		"count_mismatch_fallback": map[string]any{
			"url":     canonicalURL,
			"status":  200,
			"body":    mismatchRSC,
			"extract": true,
		},
		"extract_disabled": map[string]any{
			"url":     canonicalURL,
			"status":  200,
			"body":    rscPayload,
			"extract": false,
		},
		"oversized_error": map[string]any{
			"url":      canonicalURL,
			"status":   200,
			"body":     rscPayload,
			"maxChars": 64,
			"extract":  true,
		},
	}))

	cmd := exec.Command(nodePath, "-e", harness) //nolint:gosec // test harness invoking local node
	outBytes, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node execution failed: %v\noutput: %s", err, string(outBytes))
	}

	var results map[string]map[string]any
	if err := json.Unmarshal(outBytes, &results); err != nil {
		t.Fatalf("unmarshal node output: %v\nraw: %s", err, string(outBytes))
	}

	for _, caseName := range []string{"rsc_ok", "html_single_ok", "html_multichunk_ok"} {
		res := results[caseName]
		if res["extracted"] != true {
			t.Fatalf("%s: extracted = %v, want true", caseName, res["extracted"])
		}
		compactText, _ := res["text"].(string)
		if strings.Contains(compactText, "bloated-metadata-") {
			t.Errorf("%s: compact text did not strip heavy extraneous entry fields", caseName)
		}
		var parsed struct {
			Leaderboard struct {
				Entries             []map[string]any `json:"entries"`
				VoteCutoffISOString string           `json:"voteCutoffISOString"`
				TotalVotes          float64          `json:"totalVotes"`
				TotalModels         float64          `json:"totalModels"`
			} `json:"leaderboard"`
		}
		if err := json.Unmarshal([]byte(compactText), &parsed); err != nil {
			t.Fatalf("%s: invalid compact JSON: %v", caseName, err)
		}
		if len(parsed.Leaderboard.Entries) != 2 || parsed.Leaderboard.TotalModels != 2 || parsed.Leaderboard.TotalVotes != 9483819 {
			t.Errorf("%s: unexpected leaderboard summary: %+v", caseName, parsed.Leaderboard)
		}
		if parsed.Leaderboard.Entries[0]["rankStyleControl"] != float64(2) {
			t.Errorf("%s: expected rankStyleControl before modelKey to be preserved", caseName)
		}
	}

	for _, fallbackCase := range []struct {
		name     string
		wantText string
	}{
		{"cf_challenge_fallback", rscPayload},
		{"non_200_fallback", "<html>Access denied</html>"},
		{"count_mismatch_fallback", mismatchRSC},
		{"extract_disabled", rscPayload},
	} {
		res := results[fallbackCase.name]
		if res["extracted"] != false {
			t.Errorf("%s: extracted = %v, want false", fallbackCase.name, res["extracted"])
		}
		if res["text"] != fallbackCase.wantText {
			t.Errorf("%s: raw fallback text mismatch", fallbackCase.name)
		}
	}

	if results["oversized_error"]["error"] != "response_too_large" {
		t.Errorf("oversized_error = %v, want response_too_large", results["oversized_error"])
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}
