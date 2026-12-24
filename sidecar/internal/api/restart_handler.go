package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/pg-sage/sidecar/internal/executor"
)

var (
	restartFunc  func()
	restartDrain = &executor.ProcessChanges
)

// SetRestartFunc is called before the HTTP server starts serving.
func SetRestartFunc(fn func()) { restartFunc = fn }

type restartRequest struct {
	When     string `json:"when"`
	Revision uint64 `json:"revision"`
}

func restartHandler(w http.ResponseWriter, r *http.Request) {
	if restartFunc == nil {
		deny(w, "This process cannot restart here. Restart pg_sage from its host.", 501)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet:
		jsonResponse(w, restartDrain.Status())
	case http.MethodDelete:
		status, ok := restartDrain.Cancel()
		if !ok {
			deny(w, "No restart is waiting. Refresh the page.", 409)
			return
		}
		jsonResponse(w, status)
	case http.MethodPost:
		requestRestart(w, r, restartFunc)
	default:
		deny(w, "Choose GET, POST or DELETE.", http.StatusMethodNotAllowed)
	}
}

func requestRestart(w http.ResponseWriter, r *http.Request, start func()) {
	var req restartRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	if err != nil || !decodeRestart(body, &req) {
		deny(w, "Choose idle or now for the restart.", 400)
		return
	}
	state, ok := restartDrain.Request(req.When == "now", req.Revision, func() {
		// Leave time for the response before the server starts to drain.
		time.AfterFunc(500*time.Millisecond, start)
	})
	if !ok {
		denyCode(w, "The running changes have changed or restart has begun. Refresh the list.",
			"restart_changed", 409)
		return
	}
	jsonResponse(w, state)
}

func decodeRestart(body []byte, req *restartRequest) bool {
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return true
	} // older clients send an empty POST
	if body[0] != '{' {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(req) != nil || dec.Decode(new(any)) != io.EOF {
		return false
	}
	return req.When == "" || req.When == "idle" || req.When == "now"
}
