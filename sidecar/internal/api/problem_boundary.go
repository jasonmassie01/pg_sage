package api

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// WriteRateLimitProblem preserves the admission delay chosen by the limiter.
func WriteRateLimitProblem(w http.ResponseWriter, r *http.Request, seconds int) {
	retryProblem(w, r, "too_many_requests", max(seconds, 1), nil)
}

// Only errors are buffered, with a fixed ceiling. In particular event and
// model streams go straight through, including a flush before the first byte.
func problemResponses(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := &problemWriter{ResponseWriter: w}
		var out http.ResponseWriter = p
		if f, ok := w.(http.Flusher); ok {
			out = &problemFlusher{p, f}
		}
		next.ServeHTTP(out, r)
		if p.status >= 400 {
			p.finish(r)
		}
	})
}

type problemWriter struct {
	http.ResponseWriter
	status   int
	body     bytes.Buffer
	overflow bool
}

func (p *problemWriter) Unwrap() http.ResponseWriter { return p.ResponseWriter }

type problemFlusher struct {
	*problemWriter
	flusher http.Flusher
}

func (p *problemFlusher) Flush() {
	if p.status == 0 {
		p.WriteHeader(200)
	}
	if p.status < 400 {
		p.flusher.Flush()
	}
}

func (p *problemWriter) WriteHeader(status int) {
	if p.status != 0 {
		return
	}
	if status >= 200 {
		p.status = status
	}
	if status < 400 {
		p.ResponseWriter.WriteHeader(status)
	}
}

func (p *problemWriter) Write(b []byte) (int, error) {
	if p.status == 0 {
		p.status = 200
	}
	if p.status < 400 {
		return p.ResponseWriter.Write(b)
	}
	if p.overflow || p.body.Len()+len(b) > 128<<10 {
		p.overflow = true
		return len(b), nil
	}
	return p.body.Write(b)
}

func (p *problemWriter) finish(r *http.Request) {
	var extra map[string]json.RawMessage
	if !p.overflow && json.Unmarshal(p.body.Bytes(), &extra) == nil && extra != nil {
		// Use RawMessage so a large numeric identifier or a signed payload
		// survives unchanged. An error with no JSON uses the status fallback.
	} else {
		extra = map[string]json.RawMessage{}
	}
	p.Header().Del("Content-Length")
	p.Header().Set("Content-Type", "application/json")
	ref, code := completeProblem(extra, p.status, p.Header())
	slog.Warn("api request refused", "ref", ref, "method", r.Method, "code", code, "status", p.status)
	p.ResponseWriter.WriteHeader(p.status)
	if r.Method == http.MethodHead {
		return
	}
	if err := json.NewEncoder(p.ResponseWriter).Encode(extra); err != nil {
		slog.Warn("api problem not delivered", "ref", ref, "error", err)
	}
}

var problemByStatus = map[int]string{
	400: "invalid_request", 401: "session_ended", 403: "not_allowed", 404: "not_found",
	405: "wrong_method", 408: "service_unavailable", 409: "content_changed",
	412: "target_changed", 413: "too_big",
	415: "invalid_request", 422: "invalid_request", 429: "too_many_requests",
	500: "internal_error", 501: "not_supported", 502: "upstream_failed",
	503: "service_unavailable", 504: "upstream_failed",
}

var problemCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,79}$`)
var problemRefPattern = regexp.MustCompile(`^[0-9a-f]{6}$`)

func problemString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

func problemValue(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

func completeProblem(fields map[string]json.RawMessage, status int, h http.Header) (string, string) {
	ref, code := problemString(fields["ref"]), problemString(fields["code"])
	if !problemRefPattern.MatchString(ref) {
		ref = problemRef()
	}
	fallback := problemByStatus[status]
	if fallback == "" {
		fallback = "internal_error"
	}
	if !problemCodePattern.MatchString(code) {
		code = fallback
	}
	text, known := problems[code]
	if !known {
		text = problems[fallback]
	}
	fields["ref"], fields["code"] = problemValue(ref), problemValue(code)
	wait := ""
	if status == 429 || status == 503 {
		n, err := strconv.Atoi(h.Get("Retry-After"))
		if err != nil || n < 1 {
			n = 5
		}
		h.Set("Retry-After", strconv.Itoa(n))
		fields["retry_after"] = json.RawMessage(strconv.Itoa(n))
		wait = strconv.Itoa(n) + " seconds"
		if n == 1 {
			wait = "1 second"
		}
	}
	fill := strings.NewReplacer("{ref}", ref, "{wait}", wait, "{field}", "check the request")
	if problemString(fields["error"]) == "" {
		sentence := fill.Replace(text.happened)
		if strings.Contains(sentence, "{") {
			sentence = "pg_sage could not complete that request."
		}
		fields["error"] = problemValue(sentence)
	}
	if problemString(fields["fix"]) == "" {
		fix := fill.Replace(text.fix)
		if strings.Contains(fix, "{") {
			fix = "Review the details, then try again."
		}
		fields["fix"] = problemValue(fix)
	}
	return ref, code
}
