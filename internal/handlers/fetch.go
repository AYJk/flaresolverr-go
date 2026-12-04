package handlers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/rs/zerolog/log"
)

const (
	fetchScriptTimeout  = 20 * time.Second
	fetchMaxHeaderValue = 128
)

var allowedFetchURLs = map[string]bool{
	"https://arena.ai/leaderboard/text/overall-no-style-control?rankBy=labs": true,
	"https://arena.ai/leaderboard/chat/text?rankBy=labs&scoring=raw":         true,
	"https://arena.ai/leaderboard/chat/text?scoring=raw&rankBy=labs":         true,
}

var allowedFetchHeaders = map[string]string{
	"accept": "Accept",
	"rsc":    "RSC",
}

// inPageFetchJS executes a same-origin fetch() inside the warm session's page
// so the browser reuses its cf_clearance cookie and TLS fingerprint without a full navigation.
const inPageFetchJS = `async (url, headers) => {
	const started = performance.now();
	const controller = new AbortController();
	const timer = setTimeout(() => controller.abort(), 19000);
	try {
		const r = await fetch(url, {
			credentials: "include",
			cache: "no-store",
			headers: headers || {"Accept": "text/html,application/xhtml+xml"},
			signal: controller.signal
		});
		const text = await r.text();
		return {
			status: r.status,
			url: r.url,
			latency_ms: performance.now() - started,
			headers: Object.fromEntries(r.headers.entries()),
			length: text.length,
			text: text
		};
	} catch (e) {
		return {error: String(e)};
	} finally {
		clearTimeout(timer);
	}
}`

type fetchRequest struct {
	Session string `json:"session"`
	URL     string `json:"url"`
	Variant any    `json:"variant"`
	Headers any    `json:"headers"`
}

func buildFetchHeaders(rawVariant any, rawHeaders any) (map[string]string, bool) {
	var variant string
	hasVariant := false
	if rawVariant != nil {
		v, ok := rawVariant.(string)
		if !ok || (v != "html" && v != "rsc") {
			return nil, false
		}
		variant = v
		hasVariant = true
	}

	var headers map[string]string
	if variant == "rsc" {
		headers = map[string]string{
			"RSC":    "1",
			"Accept": "text/x-component",
		}
	} else {
		headers = map[string]string{
			"Accept": "text/html,application/xhtml+xml",
		}
	}

	if rawHeaders == nil {
		return headers, true
	}

	headerMap, ok := rawHeaders.(map[string]any)
	if !ok {
		return nil, false
	}

	hasAccept := false
	for k, rawVal := range headerMap {
		v, ok := rawVal.(string)
		if !ok {
			return nil, false
		}
		canonical, allowed := allowedFetchHeaders[strings.ToLower(strings.TrimSpace(k))]
		if !allowed {
			return nil, false
		}
		cleaned := strings.TrimSpace(v)
		if cleaned == "" || len(cleaned) > fetchMaxHeaderValue || strings.ContainsAny(cleaned, "\r\n") {
			return nil, false
		}
		if canonical == "RSC" && cleaned != "1" {
			return nil, false
		}
		if canonical == "Accept" {
			hasAccept = true
		}
		headers[canonical] = cleaned
	}

	if headers["RSC"] == "1" && !hasAccept && !hasVariant {
		headers["Accept"] = "text/x-component"
	}
	return headers, true
}

func (h *Handler) handleFetch(w http.ResponseWriter, r *http.Request, startTime time.Time) {
	if r.Method != http.MethodPost {
		h.writeJSONResponse(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}

	if !h.acceptsContentType(w, r, startTime) {
		return
	}

	const maxBodySize = 1 << 20 // 1MB
	r.Body = http.MaxBytesReader(w, r.Body, maxBodySize)
	defer closeBody(r.Body)

	buf := getBuffer()
	defer putBuffer(buf)

	if _, err := io.Copy(buf, r.Body); err != nil {
		log.Warn().Err(err).Msg("Failed to read /fetch request body")
		h.writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "invalid_fetch_request"})
		return
	}

	var req fetchRequest
	if err := json.Unmarshal(buf.Bytes(), &req); err != nil {
		log.Warn().Err(err).Msg("Failed to decode /fetch JSON request")
		h.writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "invalid_fetch_request"})
		return
	}

	fetchHeaders, validHeaders := buildFetchHeaders(req.Variant, req.Headers)
	if req.Session == "" || !allowedFetchURLs[req.URL] || !validHeaders {
		h.writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "invalid_fetch_request"})
		return
	}

	// h.sessions.Get also refreshes the session's LastUsed timestamp (Touch),
	// keeping active warm sessions alive past SESSION_TTL.
	sess, err := h.sessions.Get(req.Session)
	if err != nil {
		h.writeJSONResponse(w, http.StatusNotFound, map[string]string{"error": "session_not_found"})
		return
	}

	fetchCtx, cancel := context.WithTimeout(r.Context(), fetchScriptTimeout)
	defer cancel()

	if err := sess.LockOperation(fetchCtx); err != nil {
		log.Warn().Err(err).Str("session", req.Session).Msg("/fetch timed out waiting for session lock")
		h.writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "session_busy"})
		return
	}
	defer sess.UnlockOperation()

	page, releasePage := sess.AcquirePageWithRelease()
	if page == nil {
		h.writeJSONResponse(w, http.StatusNotFound, map[string]string{"error": "session_not_found"})
		return
	}
	defer releasePage()

	evalRes, err := page.Context(fetchCtx).Evaluate(rod.Eval(inPageFetchJS, req.URL, fetchHeaders).ByPromise())
	if err != nil {
		log.Warn().Err(err).Str("session", req.Session).Msg("/fetch page evaluate failed")
		h.writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if evalRes == nil {
		h.writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": "empty_fetch_result"})
		return
	}

	h.writeJSONResponse(w, http.StatusOK, evalRes.Value)
}
