package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/fleet"
)

func actionsListHandler(
	mgr *fleet.DatabaseManager,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		q := r.URL.Query()
		database := q.Get("database")
		if err := validateDatabaseParam(database); err != nil {
			deny(w, err.Error(), http.StatusBadRequest)
			return
		}
		if database == "" {
			database = "all"
		}
		if rejectUnknownDatabase(w, mgr, database) {
			return
		}
		page, err := parseListPage(q, actionsSort, "desc")
		if err != nil {
			deny(w, err.Error(), http.StatusBadRequest)
			return
		}
		req := actionsRequest{page: page, from: parseTimeParam(q.Get("from")),
			to: parseTimeParam(q.Get("to"))}
		displayName := responseDatabaseName(database)
		if database == "all" && mgr.InstanceCount() == 1 {
			displayName = mgr.ResolveDatabaseName(database)
		}
		sources := poolsForDatabaseSelection(mgr, database)
		if len(sources) == 0 {
			jsonResponse(w, map[string]any{
				"database": displayName, "total": 0, "total_capped": false,
				"offset": page.Offset, "limit": page.Limit,
				"actions": []any{}, "next_cursor": "",
			})
			return
		}
		keys := ledgerRegistrations(mgr, sources)
		resp, err := listActions(r.Context(), sources, req)
		if err != nil {
			writeListError(w, r, "actions", err)
			return
		}
		attachLedgerReviews(r, resp, keys)
		resp["database"] = displayName
		jsonResponse(w, resp)
	}
}

func actionDetailHandler(current *fleet.DatabaseManager) http.HandlerFunc {
	// A scoped read view authorizes the selection. Keep the live manager
	// only to reject a replacement during the read, never to find a target.
	return aggregateRead(current, func(view *fleet.DatabaseManager) http.Handler {
		return scopedActionDetail(view, current)
	}).ServeHTTP
}

func scopedActionDetail(view, current *fleet.DatabaseManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		id := r.PathValue("id")
		if id == "" {
			deny(w, "missing action id", http.StatusBadRequest)
			return
		}
		if len(r.URL.Query()["database"]) > 1 {
			deny(w, "specify database only once", http.StatusBadRequest)
			return
		}
		dbName, ok := readDatabaseParam(w, r)
		if !ok {
			return
		}
		selected, ok := resolveSingleDatabaseRequestPool(view, dbName)
		if !ok {
			deny(w, "database is required",
				http.StatusBadRequest)
			return
		}
		if selected.pool == nil || current == nil {
			deny(w, "action not found", http.StatusNotFound)
			return
		}
		inst := view.GetInstance(selected.name)
		if inst == nil || inst.Pool != selected.pool || current.GetInstance(selected.name) != inst {
			deny(w, "action not found", http.StatusNotFound)
			return
		}
		key := inst.RegistrationKey()
		action, err := queryActionByID(r.Context(), selected.pool, id)
		if err != nil || current.GetInstance(selected.name) != inst || key != inst.RegistrationKey() {
			deny(w, "action not found", http.StatusNotFound)
			return
		}
		action["database_name"] = selected.name
		attachRollbackReview(r, action, key)
		jsonResponse(w, action)
	}
}

func queryActionByID(ctx context.Context, pool *pgxpool.Pool, id string) (map[string]any, error) {
	var (
		aID            int64
		executedAt     time.Time
		actionType     string
		findingID      *int64
		sqlExecuted    string
		rollbackSQL    *string
		beforeState    []byte
		afterState     []byte
		outcome        string
		rollbackReason *string
		measuredAt     *time.Time
		verdict        *string
		verifiedAt     *time.Time
		outcomeJSON    []byte
	)
	read := func(query string) error {
		return pool.QueryRow(ctx, query, id).Scan(
			&aID, &executedAt, &actionType, &findingID,
			&sqlExecuted, &rollbackSQL, &beforeState,
			&afterState, &outcome, &rollbackReason, &measuredAt,
			&verdict, &verifiedAt, &outcomeJSON,
		)
	}
	err := read(actionDetailSQL)
	// Older targets may have the action log but lack the verification
	// table or one of its columns. Keep their original detail response.
	var pgErr *pgconn.PgError
	legacy := errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "42703")
	if legacy {
		err = read(legacyActionDetailSQL)
	}
	if err != nil {
		return nil, err
	}
	a := buildActionMap(
		aID, executedAt, actionType, findingID,
		sqlExecuted, rollbackSQL, beforeState, afterState,
		outcome, rollbackReason, measuredAt,
	)
	a["action_risk"] = deriveDisplayActionRisk(sqlExecuted)
	// Match the UTC activity ledger exactly while preserving the original timestamp.
	a["executed_at_utc"] = executedAt.UTC()
	if !legacy {
		annotateVerification(a, verdict, verifiedAt)
	}
	annotateOutcome(a, outcomeJSON)
	return a, nil
}

const actionDetailFields = `/* pg_sage */SELECT id, executed_at,
 action_type, finding_id, sql_executed, rollback_sql,
 before_state, after_state, outcome, rollback_reason,
 measured_at,`

const actionDetailFrom = ` FROM sage.action_log WHERE id = $1`
const actionDetailSQL = actionDetailFields + actionsVerificationSQL + actionDetailFrom
const legacyActionDetailSQL = actionDetailFields + ` NULL::text, NULL::timestamptz,` +
	actionOutcomeColumnSQL + actionDetailFrom
