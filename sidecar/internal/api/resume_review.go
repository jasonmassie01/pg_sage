package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/fleet"
)

type resumeRequest struct {
	UserID int    `json:"user_id"`
	Role   string `json:"role"`
	fleet.ResumeReview
}

// A reviewed request declares its intent in the header and sends its scope
// in the body. Losing either alone must never produce an unguarded release.
// Older clients send no body or the empty JSON object.
func decodeResumeRequest(r *http.Request) (*resumeRequest, error) {
	version := r.Header.Values("X-Pg-Sage-Resume")
	if len(version) > 1 || len(version) == 1 && version[0] != "reviewed-v1" {
		return nil, fleet.ErrInvalidResumeReview
	}
	var data []byte
	if r.Body != nil {
		raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, 1<<20))
		if err != nil {
			return nil, fleet.ErrInvalidResumeReview
		}
		data = bytes.Trim(raw, " \t\r\n")
	}
	if len(version) == 0 && legacyResumeBody(data) {
		return nil, nil
	}
	if !unambiguousReview(json.NewDecoder(bytes.NewReader(data)), 0) {
		return nil, fleet.ErrInvalidResumeReview
	}
	var req resumeRequest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || !errors.Is(dec.Decode(new(struct{})), io.EOF) ||
		req.UserID <= 0 || (req.Role != auth.RoleAdmin && req.Role != auth.RoleOperator) {
		return nil, fleet.ErrInvalidResumeReview
	}
	return &req, nil
}

func legacyResumeBody(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	return data[0] == '{' && data[len(data)-1] == '}' &&
		len(bytes.Trim(data[1:len(data)-1], " \t\r\n")) == 0
}

func resumeFromRequest(
	mgr *fleet.DatabaseManager, r *http.Request, database string,
) (int, error) {
	// URL.Query silently drops malformed parameters. An invalid individual
	// scope must not become a fleet release, even for an older client.
	values, err := url.ParseQuery(r.URL.RawQuery)
	dbs := values["database"]
	// Only a bare endpoint denotes the fleet. A misspelled selector such as
	// ?databse=orders must never widen an older client's request.
	if err != nil || (r.URL.RawQuery != "" &&
		(len(values) != 1 || len(dbs) != 1 || dbs[0] == "")) {
		return 0, fleet.ErrInvalidResumeReview
	}
	req, err := decodeResumeRequest(r)
	if err != nil {
		return 0, err
	}
	actor := authenticatedActor(r)
	if req == nil {
		return mgr.ResumeStrict(database, actor)
	}
	user := UserFromContext(r.Context())
	if user == nil || user.ID != req.UserID || user.Role != req.Role {
		return 0, fleet.ErrResumeChanged
	}
	return mgr.ResumeReviewed(r.Context(), database, actor, req.ResumeReview)
}
