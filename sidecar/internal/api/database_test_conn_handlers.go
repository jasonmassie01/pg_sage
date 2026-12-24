package api

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/reach"
	"github.com/pg-sage/sidecar/internal/store"
)

func testManagedDBHandler(
	deps *DatabaseDeps,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil {
			deny(w, "invalid database ID", http.StatusBadRequest)
			return
		}
		req, hasPreviewBody, ok := decodeManagedTestBody(w, r)
		if !ok {
			return
		}
		rec, err := deps.Store.Get(r.Context(), id)
		if err != nil {
			deny(w, "database not found", http.StatusNotFound)
			return
		}
		if config.ValidateDatabaseName(rec.Name) != nil {
			deny(w, "repair the alias before testing this registration", http.StatusConflict)
			return
		}
		connStr, ok := managedTestConnString(w, r, deps, id, rec, &req, hasPreviewBody)
		if !ok {
			return
		}
		result := testFromConnStringAtIP(r.Context(), connStr, req.resolvedIP)
		result.ActionIdentity = testManagedActionIdentity(r.Context(), deps, id, req,
			hasPreviewBody, connStr)
		jsonResponse(w, result)
	}
}

// decodeManagedTestBody reads an optional preview body: none tests the
// stored record, one tests the edited form.
func decodeManagedTestBody(
	w http.ResponseWriter, r *http.Request,
) (dbCreateRequest, bool, bool) {
	var req dbCreateRequest
	hasPreviewBody := false
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			if !errors.Is(err, io.EOF) {
				deny(w, "invalid request body", http.StatusBadRequest)
				return req, false, false
			}
		} else {
			hasPreviewBody = true
		}
	}
	return req, hasPreviewBody, true
}

// managedTestConnString picks what to test: the preview (falling back to
// the running or stored password), the running fleet connection, or the
// stored record.
func managedTestConnString(
	w http.ResponseWriter, r *http.Request, deps *DatabaseDeps, id int,
	rec *store.DatabaseRecord, req *dbCreateRequest, hasPreviewBody bool,
) (string, bool) {
	fleetConnStr, fleetPassword, fleetFound :=
		fleetManagedDBConnection(deps, id, rec.Name)
	if hasPreviewBody {
		return previewTestConnString(w, r, deps, id, rec, req, fleetPassword)
	}
	if fleetFound {
		return fleetConnStr, true
	}
	connStr, err := deps.Store.GetConnectionString(
		r.Context(), id)
	if err != nil {
		internalError(w, r,
			"read database credentials", err)
		return "", false
	}
	return connStr, true
}

func previewTestConnString(
	w http.ResponseWriter, r *http.Request, deps *DatabaseDeps, id int,
	rec *store.DatabaseRecord, req *dbCreateRequest, fleetPassword string,
) (string, bool) {
	if user := UserFromContext(r.Context()); user != nil && user.Role == "admin" && user.ID > 0 {
		if !applyAdminPreviewHost(w, r, req) {
			return "", false
		}
	} else if sameManagedHost(req.Host, rec.Host) {
		applyManagedTestDefaults(req)
	} else {
		if !applySafePreviewHost(w, req) {
			return "", false
		}
	}
	if reason := credentialProblem(*req, *rec, false); reason != "" {
		deny(w, reason, http.StatusBadRequest)
		return "", false
	}
	fallbackPassword := fleetPassword
	if req.Password == "" && fallbackPassword == "" {
		storedConnStr, storeErr := deps.Store.GetConnectionString(
			r.Context(), id)
		if storeErr != nil {
			internalError(w, r,
				"read database credentials", storeErr)
			return "", false
		}
		if parsed, parseErr := url.Parse(
			storedConnStr); parseErr == nil {
			fallbackPassword, _ = parsed.User.Password()
		}
	}
	if req.Password == "" && !rec.UpdatedAt.IsZero() {
		fresh, err := deps.Store.Get(r.Context(), id)
		if err != nil || !fresh.UpdatedAt.Equal(rec.UpdatedAt) {
			deny(w, "The registration changed. Reload and try again.", http.StatusConflict)
			return "", false
		}
	}
	return buildManagedTestConnString(
		*req, fallbackPassword), true
}

func fleetManagedDBConnection(
	deps *DatabaseDeps, id int, name string,
) (connStr string, password string, ok bool) {
	if deps == nil || deps.Fleet == nil {
		return "", "", false
	}
	inst := deps.Fleet.GetInstanceByDatabaseID(id)
	if inst == nil && name != "" {
		inst = deps.Fleet.GetInstance(name)
	}
	if inst == nil || (inst.DatabaseID > 0 && inst.DatabaseID != id) {
		return "", "", false
	}
	if inst.Pool != nil {
		connection := inst.Pool.Config().ConnConfig
		return connection.ConnString(), connection.Password, true
	}
	cfg := inst.ConfigSnapshot()
	// A preparing or failed store member has public metadata only. Use the
	// saved registration instead of probing with a passwordless placeholder.
	if inst.DatabaseID > 0 && cfg.Password == "" {
		return "", "", false
	}
	return cfg.ConnString(), cfg.Password, true
}

func testConnectionPreviewHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req dbCreateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			deny(w, "invalid request body",
				http.StatusBadRequest)
			return
		}

		// Refuse metadata endpoints, unsafe and unresolvable hosts.
		// Resolve ONCE here and connect to the resolved IP to
		// prevent DNS-rebinding TOCTOU (a hostname with a short
		// TTL could resolve to a public IP during the check and
		// a private IP during pgx.Connect otherwise).
		if !applyAdminPreviewHost(w, r, &req) {
			return
		}
		u := buildManagedTestURL(req, req.Password)
		result := testFromConnStringAtIP(r.Context(), u.String(), req.resolvedIP)
		result.ActionIdentity = testRequestedActionIdentity(r.Context(), req, u.String())
		jsonResponse(w, result)
	}
}

func applyAdminPreviewHost(w http.ResponseWriter, r *http.Request, req *dbCreateRequest) bool {
	if strings.TrimSpace(req.Host) == "" {
		denyCode(w, "Enter the database host.", "invalid_request", http.StatusBadRequest)
		return false
	}
	if user := UserFromContext(r.Context()); user == nil || user.Role != "admin" || user.ID <= 0 {
		return applySafePreviewHost(w, req)
	}
	ip, err := registrationAddress(r.Context(), req.Host)
	if err != nil {
		jsonResponse(w, connectionFailure(reach.Explain(err, reach.Endpoint{Host: req.Host})))
		return false
	}
	req.resolvedIP = ip
	applyManagedTestDefaults(req)
	return true
}

func applySafePreviewHost(
	w http.ResponseWriter, req *dbCreateRequest,
) bool {
	safeIP, res := resolveSafeHost(req.Host)
	switch res {
	case hostBlocked:
		deny(w,
			"connections to private/internal addresses "+
				"are not allowed",
			http.StatusBadRequest)
		return false
	case hostDNSFailed:
		deny(w,
			"could not resolve hostname",
			http.StatusBadRequest)
		return false
	}

	// Preserve the logical hostname for endpoint authorization and TLS SNI.
	// The connection helper uses only this already-validated IP for dialing.
	req.resolvedIP = safeIP
	applyManagedTestDefaults(req)
	return true
}

func applyManagedTestDefaults(req *dbCreateRequest) {
	if req.Port == 0 {
		req.Port = 5432
	}
	if req.SSLMode == "" {
		req.SSLMode = "require"
	}
}

func sameManagedHost(incoming, stored string) bool {
	return strings.EqualFold(
		strings.TrimSpace(incoming),
		strings.TrimSpace(stored),
	)
}

func buildManagedTestConnString(
	req dbCreateRequest, fallbackPassword string,
) string {
	password := req.Password
	if password == "" {
		password = fallbackPassword
	}
	return buildManagedTestURL(req, password).String()
}

func buildManagedTestURL(
	req dbCreateRequest, password string,
) *url.URL {
	applyManagedTestDefaults(&req)
	db := config.DatabaseConfig{
		Host: req.Host, Port: req.Port, Database: req.DatabaseName,
		User: req.Username, Password: password, SSLMode: req.SSLMode,
	}
	u := db.ConnURL()
	query := u.Query()
	query.Set("connect_timeout", "10")
	u.RawQuery = query.Encode()
	return u
}

// hostCheckResult describes why a host was blocked.
type hostCheckResult int

const (
	hostAllowed   hostCheckResult = iota
	hostBlocked                   // private/internal IP
	hostDNSFailed                 // DNS resolution failed
)

// resolveSafeHost validates a hostname for SSRF and returns the
// specific IP that the caller should actually connect to. For a
// literal IP input it returns the input unchanged. For a hostname
// it resolves DNS once, blocks if any resolved IP is private/loopback/
// link-local, and otherwise returns the first allowed IP string. This
// eliminates the DNS-rebinding TOCTOU window between the safety check
// and pgx.Connect's own resolution.
func resolveSafeHost(host string) (string, hostCheckResult) {
	if host == "169.254.169.254" ||
		host == "metadata.google.internal" {
		return "", hostBlocked
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() ||
			ip.IsLinkLocalUnicast() ||
			ip.IsLinkLocalMulticast() {
			return "", hostBlocked
		}
		return host, hostAllowed
	}
	addrs, err := net.LookupHost(host)
	if err != nil || len(addrs) == 0 {
		return "", hostDNSFailed
	}
	var firstAllowed string
	for _, addr := range addrs {
		resolved := net.ParseIP(addr)
		if resolved == nil {
			continue
		}
		if resolved.IsLoopback() || resolved.IsPrivate() ||
			resolved.IsLinkLocalUnicast() ||
			resolved.IsLinkLocalMulticast() {
			return "", hostBlocked
		}
		if firstAllowed == "" {
			firstAllowed = addr
		}
	}
	if firstAllowed == "" {
		return "", hostDNSFailed
	}
	return firstAllowed, hostAllowed
}
