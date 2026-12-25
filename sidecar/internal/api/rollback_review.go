package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/optimizer"
	"github.com/pg-sage/sidecar/internal/sanitize"
)

// This is an optimistic concurrency condition, never permission to run SQL.
// Both History and Inbox receive the digest of the same server-owned execution.
func rollbackIdentity(row map[string]any) (executor.RollbackReview, bool) {
	var info executor.RollbackReview
	id, _ := row["id"].(string)
	if row["record_kind"] != recordKindExecuted || row["ledger_key"] != "log:"+id {
		return info, false
	}
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != id {
		return info, false
	}
	info.ID = n
	info.At, _ = row["executed_at"].(time.Time)
	info.At = info.At.UTC()
	info.Kind, _ = row["action_type"].(string)
	info.SQL, _ = row["sql_executed"].(string)
	info.Reverse, _ = row["rollback_sql"].(string)
	info.Outcome, _ = row["outcome"].(string)
	info.Reason, _ = row["rollback_reason"].(string)
	finding, ok := row["finding_id"].(*string)
	if !ok {
		return info, false
	}
	if finding != nil {
		v, err := strconv.ParseInt(*finding, 10, 64)
		if err != nil || strconv.FormatInt(v, 10) != *finding {
			return info, false
		}
		info.Finding = &v
	}
	return info, info.Valid()
}

func rollbackDigest(u *auth.User, db, key string, info executor.RollbackReview) string {
	if key == "" || u == nil || u.ID <= 0 || db == "" || db == "all" ||
		(u.Role != auth.RoleAdmin && u.Role != auth.RoleOperator) {
		return ""
	}
	b, err := json.Marshal([]any{"rollback/v1", u.ID, u.Role, u.CreatedAt.UTC(), db, key, info})
	if err != nil {
		return ""
	}
	hash := sha256.Sum256(b)
	return hex.EncodeToString(hash[:])
}

// Name the table from the full stored statement. A row can be inspected
// without parsing its SQL in the browser or guessing a default schema.
func nameExecutedIndexTarget(row map[string]any) {
	sql, _ := row["sql_executed"].(string)
	spec, err := optimizer.ParseIndexDDL(sql)
	if err != nil || spec.TableName == "" {
		return
	}
	if spec.TableSchema == "" {
		row["index_target"] = sanitize.QuoteIdentifier(spec.TableName)
	} else {
		row["index_target"] = sanitize.QuoteQualifiedName(spec.TableSchema, spec.TableName)
	}
}

func attachRollbackReview(r *http.Request, row map[string]any, key string) {
	if row["record_kind"] == recordKindExecuted {
		nameExecutedIndexTarget(row)
	}
	row["undo_available"] = false
	row["undo_reason"] = "This change has no safe undo available."
	info, ok := rollbackIdentity(row)
	if !ok {
		return
	}
	db, _ := row["database_name"].(string)
	if hash := rollbackDigest(UserFromContext(r.Context()), db, key, info); hash != "" {
		sql, risk, unavailable := info.Preview()
		if sql == "" {
			row["rollback_unavailable"] = unavailable
			row["undo_reason"] = unavailable
			return
		}
		row["undo_available"] = true
		row["undo_reason"] = ""
		row["rollback_review"] = hash
		row["rollback_preview_sql"] = sql
		row["rollback_risk"] = risk
	}
}

// Pin the publication before any ledger read, including multi-pool aggregation.
func ledgerRegistrations(mgr *fleet.DatabaseManager, sources []namedPool) map[string]string {
	keys := make(map[string]string, len(sources))
	for _, src := range sources {
		inst := mgr.GetInstance(src.name)
		if inst != nil && inst.Pool == src.pool {
			keys[src.name] = inst.RegistrationKey()
		}
	}
	return keys
}

var rollbackTag = regexp.MustCompile(`^"[a-f0-9]{64}"$`)

type rollbackIntent struct {
	id, database, reason, tag string
}

func readRollbackIntent(w http.ResponseWriter, r *http.Request, tag string) *rollbackIntent {
	q, qerr := url.ParseQuery(r.URL.RawQuery)
	db := q.Get("database")
	id := r.PathValue("id")
	n, err := strconv.ParseInt(id, 10, 64)
	if qerr != nil || len(q["database"]) != 1 || db == "" || db == "all" ||
		validateDatabaseParam(db) != nil || err != nil || n < 1 || strconv.FormatInt(n, 10) != id {
		deny(w, "specify a single database and positive execution id", 400)
		return nil
	}
	kind, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || len(r.Header.Values("Content-Type")) != 1 || kind != "application/json" ||
		params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8") {
		deny(w, "use application/json", 415)
		return nil
	}
	reason := reviewedReasonText(json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)))
	if reason == "" {
		deny(w, "provide an executed record and a reason of 3 to 500 characters", 400)
		return nil
	}
	return &rollbackIntent{id, db, reason, tag[1 : len(tag)-1]}
}

func reviewedReasonText(dec *json.Decoder) string {
	if first, err := dec.Token(); err != nil || first != json.Delim('{') {
		return ""
	}
	fields := make(map[string]string, 2)
	for dec.More() {
		name, err := dec.Token()
		if err != nil || name != "reason" && name != "record_kind" {
			return ""
		}
		k := name.(string)
		if _, exists := fields[k]; exists {
			return ""
		}
		token, err := dec.Token()
		v, ok := token.(string)
		if err != nil || !ok {
			return ""
		}
		fields[k] = v
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return ""
	}
	reason := strings.TrimSpace(fields["reason"])
	n := utf8.RuneCountInString(reason)
	if _, err := dec.Token(); !errors.Is(err, io.EOF) ||
		fields["record_kind"] != recordKindExecuted || n < 3 || n > 500 ||
		strings.ContainsRune(reason, '\x00') {
		return ""
	}
	return reason
}

func reviewedRollback(mgr *fleet.DatabaseManager, fixed *executor.Executor,
	legacy http.HandlerFunc,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tags := r.Header.Values("If-Match")
		if len(tags) == 0 && len(r.Header.Values("X-Sage-Surface")) == 0 {
			// Earlier API clients send neither a dashboard surface nor a precondition.
			legacy(w, r)
			return
		}
		if len(tags) == 0 {
			deny(w, "refresh and review the rollback before confirming", 428)
			return
		}
		if len(tags) != 1 || !rollbackTag.MatchString(tags[0]) {
			deny(w, "use exactly one quoted rollback review", 400)
			return
		}
		if sessionUserID(r) <= 0 {
			deny(w, "a signed-in operator must review the execution", 401)
			return
		}
		intent := readRollbackIntent(w, r, tags[0])
		if intent != nil {
			intent.apply(w, r, mgr, fixed)
		}
	}
}

func (in rollbackIntent) apply(w http.ResponseWriter, r *http.Request,
	mgr *fleet.DatabaseManager, fixed *executor.Executor,
) {
	const stale = "Execution or database changed. Refresh and review the rollback again."
	if mgr == nil {
		deny(w, "rollback review unavailable, refresh the ledger", 503)
		return
	}
	inst := mgr.GetInstance(in.database)
	key := inst.RegistrationKey()
	if key == "" || inst.Pool == nil || inst.Executor == nil ||
		(fixed != nil && fixed != inst.Executor) {
		deny(w, stale, http.StatusPreconditionFailed)
		return
	}
	row, err := queryActionByID(r.Context(), inst.Pool, in.id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		deny(w, "cannot verify the execution, check the ledger before retrying", 503)
		return
	}
	info, ok := rollbackIdentity(row)
	preview, _, _ := info.Preview()
	if !ok || preview == "" || rollbackDigest(UserFromContext(r.Context()),
		in.database, key, info) != in.tag ||
		mgr.GetInstance(in.database) != inst || key != inst.RegistrationKey() {
		deny(w, stale, http.StatusPreconditionFailed)
		return
	}
	gate := reserveReviewedExecution(mgr, inst, key)
	err = inst.Executor.RollbackReviewed(r.Context(), info, in.reason, gate)
	if errors.Is(err, executor.ErrRollbackChanged) {
		deny(w, stale, http.StatusPreconditionFailed)
		return
	}
	var refusal *executor.RollbackRefusal
	if errors.As(err, &refusal) {
		deny(w, refusal.OperatorMessage(), http.StatusConflict)
		return
	}
	if err != nil {
		deny(w, "Rollback not confirmed. Check the action ledger before retrying.", 409)
		return
	}
	jsonResponse(w, map[string]any{
		"ok": true, "status": "rolled_back", "action_id": in.id, "database": in.database,
	})
}

func reserveReviewedExecution(mgr *fleet.DatabaseManager,
	inst *fleet.DatabaseInstance, key string,
) executor.ReserveRollback {
	return func(ctx context.Context, claim func() error) error {
		return mgr.WithLifecycle(ctx, func(op *fleet.LifecycleMutation) error {
			if _, err := op.ValidateReplacement(inst.Name, inst.Name, inst); err != nil ||
				key == "" || key != inst.RegistrationKey() {
				return executor.ErrRollbackChanged
			}
			return claim()
		})
	}
}

func attachLedgerReviews(r *http.Request, page map[string]any, keys map[string]string) {
	rows, _ := page["actions"].([]map[string]any)
	for _, row := range rows {
		db, _ := row["database_name"].(string)
		attachRollbackReview(r, row, keys[db])
	}
}
