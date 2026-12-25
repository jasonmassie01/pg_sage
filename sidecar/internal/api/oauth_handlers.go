package api

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
)

func oauthConfigHandler(
	provider *auth.OAuthProvider,
	providerName string,
	emergency ...config.BreakGlassConfig,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		resp := map[string]any{"enabled": provider != nil, "provider": providerName}
		ready := false
		if provider != nil {
			var reason string
			ready, reason = provider.Ready()
			resp["ready"] = ready
			if !ready {
				resp["reason"] = reason
			}
			if reason == auth.ReasonMisconfigured {
				resp["enabled"] = false
			}
		}
		if !ready && len(emergency) > 0 && emergency[0].Enabled && emergency[0].PasswordHash != "" {
			resp["emergency"] = true
		}
		jsonResponse(w, resp)
	}
}

// oauthStateCookieName is the browser-bound CSRF cookie for the
// OAuth state token. It must match the state query param on callback.
const oauthStateCookieName = "oauth_state"

func oauthAuthorizeHandler(
	provider *auth.OAuthProvider,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if provider == nil {
			deny(w, "OAuth not configured",
				http.StatusNotFound)
			return
		}
		if ssoNotReady(w, provider) {
			return
		}
		authURL, state, err := provider.AuthorizationURL()
		if err != nil {
			internalError(w, r, "oauth authorization url", err)
			return
		}
		setOAuthStateCookie(w, state)
		jsonResponse(w, map[string]string{"url": authURL})
	}
}

// setOAuthStateCookie binds state to this browser: only a request that
// echoes this cookie on the callback can complete the flow. SameSite=Lax
// still allows the top-level redirect back from the provider.
func setOAuthStateCookie(w http.ResponseWriter, state string) {
	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookieName,
		Value:    state,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   600, // 10 min — matches state TTL
	})
}

func clearOAuthStateCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

func oauthCallbackHandler(
	provider *auth.OAuthProvider,
	pool *pgxpool.Pool,
	oauthCfg *config.OAuthConfig,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if provider == nil {
			deny(w, "OAuth not configured",
				http.StatusNotFound)
			return
		}
		if ssoNotReady(w, provider) {
			return
		}
		code, state, cookieState, ok := oauthCallbackParams(w, r)
		if !ok {
			return
		}
		// Read before Exchange consumes the single-use state.
		link := provider.LinkIntentForState(state)
		identity, err := provider.Exchange(
			r.Context(), code, state, cookieState,
		)
		if err != nil {
			auditSSOFailure(r, pool, oauthCfg.Provider, err)
			writeExchangeError(w, r, err, link)
			return
		}
		if link.UserID > 0 {
			completeOAuthLink(w, r, pool, oauthCfg.Provider, identity, link)
			return
		}
		user, err := signInOAuthUser(r, pool, oauthCfg, identity)
		if err != nil {
			auditSSOFailure(r, pool, oauthCfg.Provider, err)
			writeOAuthUserError(w, r, err, auth.LinkIntent{})
			return
		}
		recordAuthEvent(r, pool, auth.AuthAuditEvent{
			Event: auth.AuditLoginSucceeded, ActorUserID: user.ID, TargetUserID: user.ID,
			Detail: map[string]any{"method": oauthCfg.Provider, "role": user.Role},
		})
		if startSession(w, r, pool, user.ID) {
			http.Redirect(w, r, "/", http.StatusFound)
		}
	}
}

// signInOAuthUser resolves the role the IdP groups grant, then finds or
// creates the user. With a role mapping the IdP is the source of truth, so
// an existing user's role is re-synced (and audited) at every login; with
// a database grant mapping so are their IdP grants (apiauth-08d).
func signInOAuthUser(
	r *http.Request, pool *pgxpool.Pool, cfg *config.OAuthConfig, id auth.Identity,
) (*auth.User, error) {
	role, err := auth.ResolveOAuthRole(cfg, id.Groups)
	if err != nil {
		return nil, err
	}
	user, err := auth.FindOrCreateOAuthUserWithConfig(r.Context(), pool, id, cfg)
	if err != nil {
		return nil, err
	}
	if auth.RoleMappingConfigured(cfg) {
		if err := syncOAuthRole(r, pool, user, role); err != nil {
			return nil, err
		}
	}
	if err := syncIdPDatabaseGrants(r, pool, cfg, user.ID, id.Groups); err != nil {
		return nil, err
	}
	return user, nil
}

// syncOAuthRole applies the mapped role to user and audits a change. The
// last admin is kept (with a warning), never demoted.
func syncOAuthRole(r *http.Request, pool *pgxpool.Pool, user *auth.User, role string) error {
	old, changed, err := auth.SyncOAuthUserRole(r.Context(), pool, user.ID, role)
	switch {
	case errors.Is(err, auth.ErrLastAdmin):
		slog.Warn("sso role sync kept the last admin; promote another admin first",
			"user_id", user.ID, "mapped_role", role)
	case err != nil:
		return err
	case changed:
		user.Role = role
		recordAuthEvent(r, pool, auth.AuthAuditEvent{
			Event: auth.AuditUserRoleChanged, ActorUserID: user.ID, TargetUserID: user.ID,
			Detail: map[string]any{"old_role": old, "new_role": role, "source": "idp"},
		})
	}
	return nil
}

// auditSSOFailure records a refused SSO sign-in with its reason code.
func auditSSOFailure(r *http.Request, pool *pgxpool.Pool, method string, err error) {
	recordAuthEvent(r, pool, auth.AuthAuditEvent{
		Event:  auth.AuditLoginFailed,
		Detail: map[string]any{"method": method, "reason": loginFailureReason(err)},
	})
}

// oauthCallbackParams reads code, state and the browser-bound state cookie,
// and clears the cookie. The cookie check defeats login CSRF where another
// party's half-finished OAuth flow completes in this browser.
func oauthCallbackParams(
	w http.ResponseWriter, r *http.Request,
) (code, state, cookieState string, ok bool) {
	code = r.URL.Query().Get("code")
	state = r.URL.Query().Get("state")
	if code == "" || state == "" {
		deny(w, "missing code or state parameter",
			http.StatusBadRequest)
		return "", "", "", false
	}
	if c, err := r.Cookie(oauthStateCookieName); err == nil {
		cookieState = c.Value
	}
	clearOAuthStateCookie(w)
	return code, state, cookieState, true
}

// startSession creates a session for userID and sets the session cookie.
// It reports false after writing an error response.
func startSession(
	w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, userID int,
) bool {
	return startSessionFor(w, r, pool, userID, auth.SessionDuration)
}

// startSessionFor is startSession with an explicit lifetime. Its cookie
// (OAuth and break-glass) is always Secure: OAuth redirect URIs are HTTPS
// or loopback, where browsers keep Secure cookies.
func startSessionFor(
	w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, userID int,
	lifetime time.Duration,
) bool {
	sessionID, err := auth.CreateSessionWithDuration(r.Context(), pool, userID, lifetime)
	if err != nil {
		deny(w, "failed to create session",
			http.StatusInternalServerError)
		return false
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "sage_session",
		Value:    sessionID,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(lifetime.Seconds()),
	})
	return true
}

// writeOAuthUserError maps identity resolution and link failures without
// logging the caller's email (G6-B11).
func writeOAuthUserError(
	w http.ResponseWriter, r *http.Request, err error, link auth.LinkIntent,
) {
	switch {
	case errors.Is(err, auth.ErrOAuthLinkRequired):
		slog.Warn("oauth login refused: account linking required")
		callbackFailure(w, r, link, ssoErrLinkRequired, http.StatusForbidden,
			"an account with this email already exists; sign in with your "+
				"password and link SSO from your profile, or ask an "+
				"administrator for an SSO link")
	case errors.Is(err, auth.ErrOAuthLinkConflict):
		slog.Warn("oauth link refused", "user_id", link.UserID, "via", link.Via)
		callbackFailure(w, r, link, ssoErrLinkConflict, http.StatusConflict,
			"this SSO identity cannot be linked to this account: it is linked "+
				"to another account, the account is already linked, or the "+
				"verified email does not match")
	case errors.Is(err, auth.ErrOAuthEmailUnverified):
		callbackFailure(w, r, link, ssoErrUnverified, http.StatusUnauthorized,
			"email not verified by identity provider")
	case errors.Is(err, auth.ErrUserDisabled):
		slog.Warn("oauth login refused: account is deactivated")
		callbackFailure(w, r, link, ssoErrUserDisabled, http.StatusForbidden,
			"this account is deactivated; ask an administrator to reactivate it")
	case errors.Is(err, auth.ErrOAuthWaiting):
		callbackFailure(w, r, link, "waiting", http.StatusForbidden,
			"Your sign-in worked. An administrator of pg_sage has to let you in first.")
	case errors.Is(err, auth.ErrOAuthNotOnList):
		callbackFailure(w, r, link, ssoErrNotOnList, http.StatusForbidden,
			"This account may not use pg_sage. Ask an administrator.")
	case errors.Is(err, auth.ErrOAuthUnmapped):
		slog.Warn("oauth login refused: no IdP group maps to a pg_sage role")
		callbackFailure(w, r, link, ssoErrNotAuthorized, http.StatusForbidden,
			"your identity provider groups do not grant access to pg_sage")
	case errors.Is(err, auth.ErrIdPGrantSync):
		slog.Error("oauth login refused: database grants from IdP groups not applied",
			"error", err)
		callbackFailure(w, r, link, ssoErrGrantsUnavailable, http.StatusServiceUnavailable,
			"your database access could not be applied; try again, or ask an administrator")
	default:
		internalError(w, r, "resolve oauth user", err)
	}
}

// writeExchangeError reports a failed code exchange or identity fetch.
func writeExchangeError(
	w http.ResponseWriter, r *http.Request, err error, link auth.LinkIntent,
) {
	if errors.Is(err, auth.ErrOAuthEmailUnverified) {
		writeOAuthUserError(w, r, err, link)
		return
	}
	slog.Error("oauth exchange failed", "error", err)
	callbackFailure(w, r, link, ssoErrFailed, http.StatusUnauthorized,
		"authentication failed")
}

// SSO callback error codes the dashboard turns into readable messages.
const (
	ssoErrLinkRequired  = "link_required"
	ssoErrLinkConflict  = "link_conflict"
	ssoErrUnverified    = "unverified"
	ssoErrNotAuthorized = "not_authorized"
	ssoErrNotOnList     = "not_on_list"
	ssoErrUserDisabled  = "user_disabled"
	ssoErrFailed        = "failed"
	// ssoErrGrantsUnavailable: the IdP grant sync failed (apiauth-08d).
	ssoErrGrantsUnavailable = "grants_unavailable"
)

// callbackFailure ends a failed OAuth callback. The callback is a top-level
// browser navigation, so a browser is redirected to the dashboard page that
// explains the code (the account page for a signed-in link, the login page
// otherwise); API clients keep the JSON status.
func callbackFailure(
	w http.ResponseWriter, r *http.Request, link auth.LinkIntent,
	code string, status int, message string,
) {
	if !wantsHTML(r) {
		deny(w, message, status)
		return
	}
	page := "/#/login"
	if link.Via == auth.LinkViaSession {
		page = "/#/profile"
	}
	http.Redirect(w, r, page+"?sso_error="+code, http.StatusFound)
}

func wantsHTML(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}
