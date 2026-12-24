package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/auth"
)

// loginRateLimitDisabled reads PG_SAGE_DISABLE_LOGIN_RATE_LIMIT=1
// at process start. Purpose: let the Playwright suite exercise dozens
// of logins per email without tripping the 5-per-15-min limiter. Never
// set this in production — it disables brute-force protection.
var loginRateLimitDisabled = os.Getenv(
	"PG_SAGE_DISABLE_LOGIN_RATE_LIMIT",
) == "1"

func loginHandler(
	pool *pgxpool.Pool,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		req, ok := decodeLogin(w, r)
		if !ok {
			return
		}
		sourceIP := requestClientIP(r)
		attempt := newLoginAttempt(ClientLimiterKey(sourceIP), req.Email)
		var known string
		if cookie, err := r.Cookie("sage_known_client"); err == nil {
			known = cookie.Value
		}
		user, session, client, err := auth.LoginWithPassword(
			r.Context(), pool, req.Email, req.Password, known, sourceIP, attempt.reserve)
		if err != nil {
			switch {
			case errors.Is(err, auth.ErrLoginLimited):
				auditPasswordFailure(r, pool, req.Email, "rate_limited")
				loginLimited(w, r, attempt.wait)
			case errors.Is(err, auth.ErrInvalidCredentials):
				auditPasswordFailure(r, pool, req.Email, "invalid_credentials")
				problem(w, r, "wrong_password", nil, err)
			default:
				attempt.refund()
				reason := "pg_sage could not complete sign-in"
				if errors.Is(err, auth.ErrPasswordLookup) {
					reason = "pg_sage cannot reach its database. Your password was not checked"
				}
				info := map[string]string{"reason": reason, "wait": "5 seconds"}
				writeProblem(w, r, "own_store_away", info, 5, err)
			}
			return
		}
		attempt.succeeded()
		setSignInCookie(w, r, "sage_session", session, auth.SessionDuration)
		setSignInCookie(w, r, "sage_known_client", client, 90*24*time.Hour)
		jsonResponse(w, map[string]any{
			"id":                   user.ID,
			"email":                user.Email,
			"role":                 user.Role,
			"must_change_password": user.MustChangePassword,
		})
	}
}

func setSignInCookie(w http.ResponseWriter, r *http.Request,
	name, value string, age time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   secureCookie(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(age.Seconds()),
	})
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// decodeLogin reads the login body; it reports false after a 400.
func decodeLogin(w http.ResponseWriter, r *http.Request) (loginRequest, bool) {
	var req loginRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		deny(w, "invalid request body", http.StatusBadRequest)
		return req, false
	}
	if req.Email == "" || req.Password == "" {
		deny(w, "email and password required", http.StatusBadRequest)
		return req, false
	}
	return req, true
}

// auditPasswordFailure records a refused password login against the
// targeted account when it exists (0 otherwise); the email is not stored.
func auditPasswordFailure(r *http.Request, pool *pgxpool.Pool, email, reason string) {
	if pool == nil {
		return
	}
	target, err := auth.UserIDByEmail(r.Context(), pool, email)
	if err != nil && !errors.Is(err, auth.ErrUserNotFound) {
		slog.Warn("login audit: looking up the targeted account failed", "error", err)
	}
	recordAuthEvent(r, pool, auth.AuthAuditEvent{
		Event: auth.AuditLoginFailed, TargetUserID: target,
		Detail: map[string]any{"method": "password", "reason": reason},
	})
}

func logoutHandler(
	pool *pgxpool.Pool,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		endCurrentSession(r, pool)
		http.SetCookie(w, &http.Cookie{
			Name:     "sage_session",
			Value:    "",
			Path:     "/",
			HttpOnly: true,
			Secure:   secureCookie(r),
			SameSite: http.SameSiteLaxMode,
			MaxAge:   -1,
		})
		jsonResponse(w, map[string]string{
			"status": "logged out",
		})
	}
}

func meHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r.Context())
		if user == nil {
			deny(w, "not authenticated",
				http.StatusUnauthorized)
			return
		}
		response := map[string]any{
			"id":                   user.ID,
			"email":                user.Email,
			"role":                 user.Role,
			"must_change_password": user.MustChangePassword,
			"password_login":       user.HasPassword,
		}
		if mode, ok := r.Context().Value(authModeContextKey).(string); ok {
			response["auth_mode"] = mode
		}
		jsonResponse(w, response)
	}
}

func listUsersHandler(
	pool *pgxpool.Pool, review ...bool,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		users, err := auth.ListUsers(r.Context(), pool)
		if err != nil {
			deny(w, "failed to list users",
				http.StatusInternalServerError)
			return
		}
		var upgraded time.Time
		if len(review) > 0 && review[0] {
			err = pool.QueryRow(r.Context(), `SELECT applied_at FROM sage.schema_migrations
 WHERE id='ddlUsersPending'`).Scan(&upgraded)
			if err != nil {
				slog.Warn("read prior sign-in policy date", "error", err)
			}
		}
		type userResp struct {
			PriorSignIn   bool       `json:"prior_sign_in,omitempty"`
			ID            int        `json:"id"`
			Email         string     `json:"email"`
			Role          string     `json:"role"`
			CreatedAt     time.Time  `json:"created_at"`
			LastLogin     *time.Time `json:"last_login"`
			SSOLinked     bool       `json:"sso_linked"`
			SSOIssuer     string     `json:"sso_issuer"`
			PasswordLogin bool       `json:"password_login"`
			Disabled      bool       `json:"disabled"`
			DisabledAt    *time.Time `json:"disabled_at"`
			PendingSince  *time.Time `json:"pending_since,omitempty"`
		}
		resp := make([]userResp, len(users))
		for i, u := range users {
			resp[i] = userResp{
				PriorSignIn: u.DisabledAt == nil && !u.PasswordLogin && u.SSOIssuer != "" && u.CreatedAt.Before(upgraded),
				ID:          u.ID, Email: u.Email, Role: u.Role,
				CreatedAt: u.CreatedAt, LastLogin: u.LastLogin,
				SSOLinked: u.SSOIssuer != "", SSOIssuer: u.SSOIssuer,
				PasswordLogin: u.PasswordLogin,
				Disabled:      u.DisabledAt != nil, DisabledAt: u.DisabledAt, PendingSince: u.PendingSince,
			}
		}
		jsonResponse(w, map[string]any{"users": resp})
	}
}

type createUserRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Role     string `json:"role"`
	// SSOOnly creates a user with no password who signs in only after an
	// admin-issued link grant binds an SSO identity (D7).
	SSOOnly bool `json:"sso_only"`
}

// validate returns a client-facing error message, or "" when valid. It
// normalizes the email (trimmed, lower case): one identity per address.
func (req *createUserRequest) validate() string {
	if req.Role == "" {
		req.Role = auth.RoleViewer
	}
	req.Email = auth.NormalizeEmail(req.Email)
	switch {
	case req.SSOOnly && req.Email == "":
		return "email required"
	case req.SSOOnly && req.Password != "":
		return "an SSO-only user cannot have a password"
	case !req.SSOOnly && (req.Email == "" || req.Password == ""):
		return "email and password required"
	case !auth.IsValidRole(req.Role):
		return "invalid role"
	}
	if !req.SSOOnly {
		if err := auth.ValidatePassword(req.Email, req.Password); err != nil {
			return err.Error()
		}
	}
	if _, err := auth.ValidateEmail(req.Email); err != nil {
		return "invalid email address"
	}
	return ""
}

func createUserHandler(
	pool *pgxpool.Pool,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req createUserRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			deny(w, "invalid request body",
				http.StatusBadRequest)
			return
		}
		if msg := req.validate(); msg != "" {
			deny(w, msg, http.StatusBadRequest)
			return
		}
		var id int
		var err error
		if req.SSOOnly {
			id, err = auth.CreateSSOOnlyUser(r.Context(), pool, req.Email, req.Role)
		} else {
			id, err = auth.CreateUser(r.Context(), pool,
				req.Email, req.Password, req.Role)
		}
		if err != nil {
			writeCreateUserError(w, r, err)
			return
		}
		recordAuthEvent(r, pool, auth.AuthAuditEvent{
			Event: auth.AuditUserCreated, ActorUserID: actorID(r), TargetUserID: id,
			Detail: map[string]any{"role": req.Role, "sso_only": req.SSOOnly},
		})
		w.WriteHeader(http.StatusCreated)
		jsonResponse(w, map[string]any{
			"id":       id,
			"email":    req.Email,
			"role":     req.Role,
			"sso_only": req.SSOOnly,
		})
	}
}

// writeCreateUserError maps a store refusal: a policy failure is 400, an
// email already in use 409, anything else 500. Nothing logged carries the
// email or the password.
func writeCreateUserError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, auth.ErrPasswordPolicy):
		deny(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, auth.ErrEmailInUse) || isUniqueViolation(err):
		// A unique violation is a concurrent create of the same email.
		deny(w, "a user with this email already exists", http.StatusConflict)
	default:
		internalError(w, r, "create user", err)
	}
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation
}

func deleteUserHandler(
	pool *pgxpool.Pool,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		idStr := r.PathValue("id")
		id, err := strconv.Atoi(idStr)
		if err != nil || id < 1 {
			deny(w, "invalid user ID",
				http.StatusBadRequest)
			return
		}

		// Prevent self-deletion.
		caller := UserFromContext(r.Context())
		if caller != nil && caller.ID == id {
			deny(w, "cannot delete your own account",
				http.StatusForbidden)
			return
		}

		if err := auth.DeleteUserPreservingAdmin(
			r.Context(), pool, id,
		); err != nil {
			writeDeleteUserError(w, r, err)
			return
		}
		recordAuthEvent(r, pool, auth.AuthAuditEvent{
			Event: auth.AuditUserDeleted, ActorUserID: actorID(r), TargetUserID: id,
		})
		jsonResponse(w, map[string]string{
			"status": "deleted",
		})
	}
}

func updateUserRoleHandler(
	pool *pgxpool.Pool,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		idStr := r.PathValue("id")
		id, err := strconv.Atoi(idStr)
		if err != nil || id < 1 {
			deny(w, "invalid user ID",
				http.StatusBadRequest)
			return
		}
		var req struct {
			Role string `json:"role"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			deny(w, "invalid request body",
				http.StatusBadRequest)
			return
		}

		if req.Role != auth.RoleAdmin {
			caller := UserFromContext(r.Context())
			if caller != nil && caller.ID == id {
				deny(w, "cannot change your own admin role",
					http.StatusForbidden)
				return
			}
		}

		oldRole, _ := auth.UserRole(r.Context(), pool, id)
		if err := auth.UpdateUserRolePreservingAdmin(
			r.Context(), pool, id, req.Role,
		); err != nil {
			writeRoleUpdateError(w, r, err)
			return
		}
		recordAuthEvent(r, pool, auth.AuthAuditEvent{
			Event: auth.AuditUserRoleChanged, ActorUserID: actorID(r), TargetUserID: id,
			Detail: map[string]any{"old_role": oldRole, "new_role": req.Role,
				"source": "api"},
		})
		jsonResponse(w, map[string]string{
			"status": "updated",
		})
	}
}

func writeRoleUpdateError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, auth.ErrInvalidRole):
		deny(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, auth.ErrUserNotFound):
		deny(w, "user not found", http.StatusNotFound)
	case errors.Is(err, auth.ErrLastAdmin):
		deny(w, "cannot demote the last admin", http.StatusForbidden)
	default:
		internalError(w, r, "update user role", err)
	}
}
