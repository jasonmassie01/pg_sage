package api

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
)

// problemText is one refusal: what happened, and one thing to do.
type problemText struct {
	status        int
	happened, fix string
}

// problems is the shared vocabulary for client actions and retries.
var problems = map[string]problemText{
	"wrong_password": {http.StatusUnauthorized, "That email or password is not right.",
		"Try again, or ask for a new password."},
	"too_many_tries": {http.StatusTooManyRequests, "There were too many tries to sign in.",
		"Wait {wait}, then try again."},
	"own_store_away": {http.StatusServiceUnavailable,
		"{reason}.",
		"Wait {wait}, then try again."},
	"request_changed": {http.StatusConflict,
		"This changed while you were looking at it.", "Look at it again, then choose."},
	"target_changed": {http.StatusConflict,
		"This changed while you were looking at it.", "Look at it again, then choose."},
	"setting_invalid": {http.StatusBadRequest,
		"This setting does not work: {why}.", "Change it, then press Save again."},
	"session_ended": {401, "You were signed out.",
		"Sign in again."},
	"not_allowed": {403, "Your account may not do this.",
		"Ask an operator or an admin."},
	"human_approval_required": {403, "Only a person who is signed in may do this.",
		"Sign in to pg_sage and do it there."},
	"not_found": {404, "This is not here any more.",
		"Go back to the list."},
	"unknown_database": {404, "pg_sage does not know this database.",
		"Choose one from the list."},
	"choose_database": {400, "pg_sage needs to know which database you mean.",
		"Choose one at the top of the page."},
	"invalid_request": {400, "One field is not right: {field}.",
		"Change it and press Save again."},
	"content_changed": {409, "This changed while you were looking at it.",
		"Look at it again, then choose."},
	"not_pending": {409, "{who} has already answered this.",
		"You don't need to do anything."},
	"already_running": {409, "This change is already running.",
		"Wait for the result."},
	"not_in_place": {409, "This change is not in place any more.",
		"You don't need to do anything."},
	"changed_since": {409, "It was changed again on {date}.",
		"Press Undo anyway to go back to the old setting."},
	"cannot_undo": {409, "This cannot be undone.",
		"Look at Details to see why."},
	"permission_changed": {409, "Somebody else changed this a moment ago.",
		"Look at it again, then choose."},
	"confirm_required": {400, "This lets pg_sage do more by itself, so it asks you once more.",
		"Read what changes, then choose."},
	"invalid_hours": {400, "These hours do not work: {why}.",
		"Choose other hours, then press Save again."},
	"not_saved": {503, "pg_sage could not save this, so nothing changed.",
		"Try again in a moment."},
	"use_permission": {410, "This button is gone.",
		"Choose what pg_sage may do under Permission."},
	"emergency_stop": {409, "All changes are stopped on this database, so nothing runs.",
		"Press Resume changes when you are ready."},
	"executor_disabled": {409, "Changes are switched off for this database, so nothing runs.",
		"Ask an admin to switch changes on for this database."},
	"db_unavailable": {503, "pg_sage cannot reach this database right now.",
		"Check that the database server is running."},
	"starting": {503, "pg_sage is still starting.",
		"Wait a moment. This page updates by itself."},
	"model_off": {503, "No AI model is connected.",
		"Connect one in Settings. All checks work without it."},
	"model_no_answer": {502, "The AI model did not answer.",
		"Try again in a moment."},
	"model_key": {502, "The AI model did not accept the key.",
		"Check the key in Settings."},
	"model_limit": {429, "The AI limit for today is used up.",
		"Wait until {time}, or raise it in Settings."},
	"channel_failed": {502, "The test message did not arrive: {error}",
		"Check the address of this channel, then send it again."},
	"set_in_file": {409, "This comes from the settings file, so it cannot be changed here.",
		"Change it in the file on the server."},
	"too_big": {413, "This is too long.",
		"Make it shorter and try again."},
	"over": {409, "It is already over, and nothing was ended.",
		"You don't need to do anything."},
	"too_many_running": {409, "Two test restores are running already.",
		"Try again when one is done."},
	"not_configured": {409, "pg_sage cannot test a restore by itself here.",
		"Follow the steps to do it by hand."},
	"costs_money": {409, "This costs money: {estimate}.",
		"Look at the price, then choose."},
	"db_starting": {422, "The database server is starting.",
		"Wait a minute, then try again."},
	"db_unknown": {422, "The connection failed for a reason pg_sage does not know.",
		"Look at Details with the person who runs the server."},
	"setting_retired": {400, "pg_sage does not use this setting any more. {instead}",
		"Remove it."},
	"key_missing": {409, "pg_sage can no longer read its saved passwords.",
		"Enter them again, or put the old key file back."},
	"ai_key_missing": {422, "This service needs a key.",
		"Make a key in your account there, then paste it here."},
	"no_key": {409, "pg_sage has no safe place for this secret.",
		"Give it a folder that it can write, as Details show."},
	"password_needed": {400, "The server changed.",
		"Enter the password again."},
	"one_database_only": {409, "This pg_sage looks after one database only.",
		"Follow the steps to add a second one."},
	"wrong_method": {405, "This address does not take that kind of call.",
		"Look at the list of routes in the docs."},
	"too_many_requests": {429, "There were too many calls in a short time.",
		"Wait {wait}, then try again."},
	"internal_error": {500, "Something went wrong inside pg_sage.",
		"Try again. If it stays, send the code {ref} with your report."},
	"service_unavailable": {503, "pg_sage cannot finish this request right now.", "Try again in a moment."},
	"upstream_failed":     {502, "Another service did not answer.", "Check its connection and try again."},
	"not_supported":       {501, "This installation cannot do that.", "Check the deployment settings."},
}

// problem answers a refusal in plain words. cause is never sent: the log
// line and the answer share ref, so an administrator can find it.
func problem(
	w http.ResponseWriter, r *http.Request, code string,
	values map[string]string, cause error,
) {
	writeProblem(w, r, code, values, 0, cause)
}

func retryProblem(w http.ResponseWriter, r *http.Request, code string, seconds int, cause error) {
	wait := strconv.Itoa(seconds) + " seconds"
	if seconds == 1 {
		wait = "1 second"
	}
	writeProblem(w, r, code, map[string]string{"wait": wait}, seconds, cause)
}

func writeProblem(w http.ResponseWriter, r *http.Request, code string, values map[string]string,
	seconds int, cause error) {
	text, known := problems[code]
	if !known {
		internalError(w, r, "unknown problem code "+code, cause)
		return
	}
	ref := problemRef()
	slog.Warn("api refused a request", "code", code, "ref", ref,
		"method", r.Method, "route", r.Pattern, "cause_type", fmt.Sprintf("%T", cause))
	happened, fix := text.happened, strings.ReplaceAll(text.fix, "{ref}", ref)
	for name, value := range values {
		// A value may be a whole sentence; the template ends it.
		part := strings.TrimSuffix(value, ".")
		happened = strings.ReplaceAll(happened, "{"+name+"}", part)
		fix = strings.ReplaceAll(fix, "{"+name+"}", part)
	}
	answer := map[string]any{"error": happened, "fix": fix, "code": code, "ref": ref}
	if seconds <= 0 && (text.status == 503 || text.status == 429) {
		seconds = 5
	}
	if seconds > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		answer["retry_after"] = seconds
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(text.status)
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		slog.Warn("api answer not written", "ref", ref, "error", err)
	}
}

func problemRef() string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		slog.Warn("no random reference for a refusal", "error", err)
	}
	return hex.EncodeToString(b[:])
}
