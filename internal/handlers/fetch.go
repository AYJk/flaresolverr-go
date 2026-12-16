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
	fetchScriptTimeout    = 22 * time.Second
	fetchLockTimeout      = 6 * time.Second
	fetchMaxHeaderValue   = 128
	fetchMaxSessionLength = 256
	fetchMaxTextChars     = 4 * 1024 * 1024
	fetchMaxResponseBytes = 7_500_000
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

// extractLeaderboardJS parses Arena leaderboard payloads inside Chromium's V8
// engine from either RSC Flight rows or HTML self.__next_f script chunks and
// emits compact JSON `{"leaderboard":{...}}`, cutting >95% of CDP + HTTP IPC
// payload while falling back losslessly to raw text on any anomaly or non-200.
const extractLeaderboardJS = `
const ARENA_LEADERBOARD_URL_RE = /^https:\/\/(?:www\.)?arena\.ai\/leaderboard(?:\/|\?|$)/i;
const ARENA_ENTRY_KEYS = new Set([
	'rank',
	'rankUpper',
	'rankLower',
	'modelKey',
	'modelDisplayName',
	'rating',
	'ratingUpper',
	'ratingLower',
	'votes',
	'modelOrganization',
	'isDay1'
]);

function isArenaLeaderboardUrl(candidate) {
	return typeof candidate === 'string' && ARENA_LEADERBOARD_URL_RE.test(candidate);
}

function hasChallengeHeader(headersObj) {
	if (!headersObj || typeof headersObj !== 'object') {
		return false;
	}
	const names = Object.keys(headersObj);
	for (let i = 0; i < names.length; i++) {
		if (names[i].toLowerCase() === 'cf-mitigated') {
			const val = String(headersObj[names[i]] || '').toLowerCase();
			if (val.indexOf('challenge') >= 0) {
				return true;
			}
		}
	}
	return false;
}

function sliceBalancedJsonObject(src, start) {
	if (start < 0 || start >= src.length || src.charCodeAt(start) !== 123) {
		return null;
	}
	let depth = 0;
	let inString = false;
	let strStart = -1;
	let lastKey = null;
	let expectKey = false;
	const containers = [];

	for (let i = start, n = src.length; i < n; i++) {
		const ch = src.charCodeAt(i);
		if (inString) {
			if (ch === 92) {
				i++;
				continue;
			}
			if (ch === 34) {
				if (expectKey) {
					const rawKey = src.slice(strStart, i);
					lastKey = rawKey.indexOf('\\') >= 0
						? JSON.parse('"' + rawKey + '"')
						: rawKey;
				}
				inString = false;
			}
			continue;
		}
		if (ch === 34) {
			inString = true;
			strStart = i + 1;
			lastKey = null;
			continue;
		}
		if (ch === 123) {
			depth++;
			containers.push(new Set());
			expectKey = true;
			lastKey = null;
		} else if (ch === 125) {
			containers.pop();
			depth--;
			expectKey = false;
			lastKey = null;
			if (depth === 0) {
				return src.slice(start, i + 1);
			}
		} else if (ch === 58) {
			if (expectKey && lastKey !== null && containers.length > 0) {
				const top = containers[containers.length - 1];
				if (top !== null) {
					if (top.has(lastKey)) {
						return null;
					}
					top.add(lastKey);
				}
			}
			expectKey = false;
			lastKey = null;
		} else if (ch === 44) {
			expectKey = containers.length > 0 && containers[containers.length - 1] !== null;
			lastKey = null;
		} else if (ch === 91) {
			containers.push(null);
			expectKey = false;
			lastKey = null;
		} else if (ch === 93) {
			containers.pop();
			expectKey = false;
			lastKey = null;
		}
	}
	return null;
}

function buildCompactLeaderboardJson(lbJsonText) {
	const lb = JSON.parse(lbJsonText);
	if (!lb || typeof lb !== 'object' || !Array.isArray(lb.entries) || lb.entries.length === 0) {
		return null;
	}
	if (typeof lb.totalModels === 'number') {
		if (!Number.isInteger(lb.totalModels) || lb.entries.length !== lb.totalModels) {
			return null;
		}
	}
	if (typeof lb.voteCutoffISOString !== 'string'
			|| lb.voteCutoffISOString.length < 4
			|| lb.voteCutoffISOString === '$undefined') {
		return null;
	}
	if (typeof lb.totalVotes !== 'number' || !Number.isFinite(lb.totalVotes)) {
		return null;
	}
	const rawEntries = lb.entries;
	const compactEntries = new Array(rawEntries.length);
	for (let i = 0; i < rawEntries.length; i++) {
		const entry = rawEntries[i];
		if (!entry || typeof entry !== 'object' || Array.isArray(entry)) {
			return null;
		}
		const filtered = {};
		const hasModelKey = Object.prototype.hasOwnProperty.call(entry, 'modelKey');
		let seenModelKey = false;
		const keys = Object.keys(entry);
		for (let j = 0; j < keys.length; j++) {
			const key = keys[j];
			if (key === 'modelKey') {
				seenModelKey = true;
			}
			if (ARENA_ENTRY_KEYS.has(key)
					|| (key === 'rankStyleControl' && hasModelKey && !seenModelKey)) {
				filtered[key] = entry[key];
			}
		}
		compactEntries[i] = filtered;
	}
	const compactLb = {
		entries: compactEntries,
		voteCutoffISOString: lb.voteCutoffISOString,
		totalVotes: lb.totalVotes
	};
	if (typeof lb.totalModels === 'number') {
		compactLb.totalModels = lb.totalModels;
	}
	return JSON.stringify({ leaderboard: compactLb });
}

function extractFromFlightText(src) {
	const needle = '"leaderboard":';
	let cursor = 0;
	while (cursor < src.length) {
		const idx = src.indexOf(needle, cursor);
		if (idx < 0) {
			return null;
		}
		let brace = idx + needle.length;
		while (brace < src.length && src.charCodeAt(brace) <= 32) {
			brace++;
		}
		if (brace < src.length && src.charCodeAt(brace) === 123) {
			const sliced = sliceBalancedJsonObject(src, brace);
			if (sliced !== null) {
				try {
					const compact = buildCompactLeaderboardJson(sliced);
					if (compact !== null) {
						return compact;
					}
				} catch (_) {
					// Continue scanning in case another "leaderboard" object follows.
				}
			}
		}
		cursor = idx + needle.length;
	}
	return null;
}

function decodeNextFStringAt(html, quoteIdx) {
	if (quoteIdx < 0 || quoteIdx >= html.length || html.charCodeAt(quoteIdx) !== 34) {
		return null;
	}
	let i = quoteIdx + 1;
	const n = html.length;
	while (i < n) {
		const ch = html.charCodeAt(i);
		if (ch === 92) {
			i += 2;
			continue;
		}
		if (ch === 34) {
			try {
				return {
					chunk: JSON.parse(html.slice(quoteIdx, i + 1)),
					nextIndex: i + 1
				};
			} catch (_) {
				return { chunk: null, nextIndex: i + 1 };
			}
		}
		i++;
	}
	return null;
}

function extractFromNextFScripts(html, startOffset) {
	const marker = '__next_f.push([1,';
	let cursor = Math.max(0, startOffset || 0);
	let combined = '';
	while (cursor < html.length) {
		const mIdx = html.indexOf(marker, cursor);
		if (mIdx < 0) {
			break;
		}
		let quoteIdx = mIdx + marker.length;
		while (quoteIdx < html.length && html.charCodeAt(quoteIdx) <= 32) {
			quoteIdx++;
		}
		const parsed = decodeNextFStringAt(html, quoteIdx);
		if (!parsed) {
			cursor = quoteIdx + 1;
			continue;
		}
		cursor = parsed.nextIndex;
		if (typeof parsed.chunk === 'string' && parsed.chunk.length > 0) {
			combined += parsed.chunk;
			if (combined.indexOf('"leaderboard":') >= 0) {
				const compact = extractFromFlightText(combined);
				if (compact !== null) {
					return compact;
				}
			}
		}
	}
	return null;
}

function extractArenaLeaderboard(text) {
	if (typeof text !== 'string' || text.length === 0) {
		return null;
	}
	try {
		if (text.indexOf('"leaderboard":') >= 0) {
			const direct = extractFromFlightText(text);
			if (direct !== null) {
				return direct;
			}
		}
		const escIdx = text.indexOf('\\"leaderboard\\":');
		const marker = '__next_f.push([1,';
		if (escIdx >= 0) {
			const mIdx = text.lastIndexOf(marker, escIdx);
			if (mIdx >= 0) {
				let quoteIdx = mIdx + marker.length;
				while (quoteIdx < text.length && text.charCodeAt(quoteIdx) <= 32) {
					quoteIdx++;
				}
				const single = decodeNextFStringAt(text, quoteIdx);
				if (single && typeof single.chunk === 'string') {
					const fast = extractFromFlightText(single.chunk);
					if (fast !== null) {
						return fast;
					}
				}
				return extractFromNextFScripts(text, mIdx);
			}
		} else if (text.indexOf(marker) >= 0
				&& (text.indexOf('\\"entries\\":') >= 0
					|| text.indexOf('\\"voteCutoffISOString\\":') >= 0)) {
			return extractFromNextFScripts(text, 0);
		}
	} catch (_) {
		return null;
	}
	return null;
}
`

// inPageFetchJS executes a same-origin fetch() inside the warm session's page
// and extracts compact Arena leaderboard JSON in-place within V8 when enabled.
const inPageFetchJS = `async (url, headers, maxChars, extractEnabled) => {` + extractLeaderboardJS + `
	const started = performance.now();
	const controller = new AbortController();
	const timer = setTimeout(() => controller.abort(), 19000);
	try {
		const r = await fetch(url, {
			credentials: "include",
			cache: "no-store",
			redirect: "follow",
			headers: headers || {"Accept": "text/html,application/xhtml+xml"},
			signal: controller.signal
		});
		const text = await r.text();
		const rawLength = text.length;
		if (rawLength > maxChars) {
			return {error: "response_too_large", raw_length: rawLength};
		}
		const responseHeaders = Object.fromEntries(r.headers.entries());
		let payloadText = text;
		let extracted = false;
		if (extractEnabled
				&& r.status === 200
				&& !hasChallengeHeader(responseHeaders)
				&& (isArenaLeaderboardUrl(url) || isArenaLeaderboardUrl(r.url))) {
			const compact = extractArenaLeaderboard(text);
			if (typeof compact === "string" && compact.length > 0) {
				payloadText = compact;
				extracted = true;
			}
		}
		return {
			status: r.status,
			url: r.url,
			latency_ms: performance.now() - started,
			headers: responseHeaders,
			extracted: extracted,
			raw_length: rawLength,
			length: payloadText.length,
			text: payloadText
		};
	} catch (e) {
		const msg = (e && e.name === "AbortError") ? "timeout" : String((e && e.message) || e);
		return {error: msg};
	} finally {
		clearTimeout(timer);
	}
}`

type fetchRequest struct {
	Session string `json:"session"`
	URL     string `json:"url"`
	Variant any    `json:"variant"`
	Headers any    `json:"headers"`
	Extract any    `json:"extract"`
}

func parseExtractFlag(raw any) (bool, bool) {
	if raw == nil {
		return true, true
	}
	switch v := raw.(type) {
	case bool:
		return v, true
	case string:
		if v == "leaderboard" {
			return true, true
		}
	}
	return false, false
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
	extractEnabled, validExtract := parseExtractFlag(req.Extract)
	if req.Session == "" || len(req.Session) > fetchMaxSessionLength || !allowedFetchURLs[req.URL] || !validHeaders || !validExtract {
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

	lockCtx, cancelLock := context.WithTimeout(r.Context(), fetchLockTimeout)
	lockErr := sess.LockOperation(lockCtx)
	cancelLock()
	if lockErr != nil {
		log.Warn().Err(lockErr).Str("session", req.Session).Msg("/fetch timed out waiting for session lock")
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

	fetchCtx, cancelFetch := context.WithTimeout(r.Context(), fetchScriptTimeout)
	sess.SetActiveCancel(cancelFetch)
	defer func() {
		sess.SetActiveCancel(nil)
		cancelFetch()
	}()

	evalRes, err := page.Context(fetchCtx).Evaluate(
		rod.Eval(inPageFetchJS, req.URL, fetchHeaders, fetchMaxTextChars, extractEnabled).ByPromise(),
	)
	if err != nil {
		log.Warn().Err(err).Str("session", req.Session).Msg("/fetch page evaluate failed")
		h.writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": "fetch_failed", "message": "page_evaluate_failed"})
		return
	}
	if evalRes == nil {
		h.writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": "fetch_failed", "message": "empty_fetch_result"})
		return
	}

	if errVal := evalRes.Value.Get("error"); !errVal.Nil() {
		errMsg := errVal.Str()
		if len(errMsg) > 200 {
			errMsg = errMsg[:200]
		}
		log.Warn().Str("session", req.Session).Str("reason", errMsg).Msg("/fetch in-page script reported error")
		h.writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": "fetch_failed", "message": errMsg})
		return
	}

	rawJSON, marshalErr := evalRes.Value.MarshalJSON()
	if marshalErr != nil {
		h.writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": "fetch_failed", "message": "marshal_failed"})
		return
	}
	if len(rawJSON) > fetchMaxResponseBytes {
		log.Warn().Str("session", req.Session).Int("bytes", len(rawJSON)).Msg("/fetch response exceeds maximum size")
		h.writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": "fetch_failed", "message": "response_too_large"})
		return
	}

	log.Debug().
		Str("session", req.Session).
		Int("status", evalRes.Value.Get("status").Int()).
		Bool("extracted", evalRes.Value.Get("extracted").Bool()).
		Int("raw_chars", evalRes.Value.Get("raw_length").Int()).
		Int("ipc_chars", evalRes.Value.Get("length").Int()).
		Msg("/fetch completed")

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(rawJSON)
}
