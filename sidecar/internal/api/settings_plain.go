package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/earned"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/store"
)

// These settings already have durable, process-wide owners. Database-specific
// permission and backup choices keep their own registration/version checks.
var plainKeys = map[string]string{
	"change_window": "trust.maintenance_window",
	"weekly_note":   "briefing.schedule",
	"ai_limit":      "llm.daily_tokens",
	"public_url":    "api.public_url",
}

func plainValues(c *config.Config) map[string]any {
	schedule := c.Briefing.Schedule
	switch schedule {
	case "", "off":
		schedule = "Off"
	case "0 9 * * 1":
		schedule = "Monday"
	case "0 9 * * 5":
		schedule = "Friday"
	}
	return map[string]any{"change_window": c.Trust.MaintenanceWindow, "weekly_note": schedule,
		"ai_limit": float64(c.LLM.DailyTokens), "public_url": c.API.PublicURL,
		"uses_daily_tokens": c.LLM.UseDailyTokens,
		"ai_enabled":        c.LLM.Enabled, "ai_model": c.LLM.Model,
		"redact_numbers": c.LLM.RedactNumericLiterals}
}

func plainSettingsHandler(cs *store.ConfigStore, fm *fleet.DatabaseManager,
	controller *config.ConfigController, _ configBaseSource) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		if len(r.URL.Query()["database"]) > 1 {
			deny(w, "Choose one database.", 400)
			return
		}
		name, ok := casesDatabaseSelection(w, r, fm)
		if !ok {
			return
		}
		result := map[string]any{"database": name, "editable": false}
		if _, scoped := visibleDatabasesFrom(r.Context()); scoped || name != "all" {
			jsonResponse(w, result)
			return
		}
		if controller == nil {
			deny(w, "Could not load the current settings.", 503)
			return
		}
		desired := controller.Desired()
		if desired.Config == nil {
			deny(w, "Could not load the current settings.", 503)
			return
		}
		locks := map[string]string{}
		for key, path := range plainKeys {
			if desired.Config.IsExplicit(path) {
				locks[key] = path
			}
		}
		u := UserFromContext(r.Context())
		result["editable"] = cs != nil && u != nil && u.Role == "admin" && u.ID > 0 &&
			earned.CheckHumanApprover(cardApprover(r)) == nil
		result["values"] = plainValues(desired.Config)
		result["set_in_file"] = locks
		result["generation"] = desired.Generation
		result["pending_restart"] = controller.PendingRestart()
		jsonResponse(w, result)
	}
}

type plainEdit struct {
	Value any `json:"value"`
	Was   any `json:"was"`
}

var errInvalidPlainSetting = errors.New("invalid setting value")

func plainChange(key string, value any) (string, error) {
	text, isString := value.(string)
	switch key {
	case "change_window":
		if isString && strings.TrimSpace(text) != "" && len(text) <= 200 &&
			config.ValidateMaintenanceWindow(text) == nil {
			return text, nil
		}
	case "public_url":
		if isString {
			return config.PublicURL(text)
		}
	case "ai_limit":
		if n, ok := value.(float64); ok && n == float64(int(n)) &&
			config.CheckDailyTokens(int(n)) == nil {
			return strconv.Itoa(int(n)), nil
		}
	case "weekly_note":
		switch text {
		case "Off":
			return "off", nil
		case "Monday":
			return "0 9 * * 1", nil
		case "Friday":
			return "0 9 * * 5", nil
		}
	}
	return "", errInvalidPlainSetting
}

func decodePlainEdit(w http.ResponseWriter, r *http.Request) (plainEdit, bool) {
	var p plainEdit
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err != nil || !unambiguousReview(json.NewDecoder(bytes.NewReader(raw)), 0) ||
		d.Decode(&p) != nil || !errors.Is(d.Decode(new(struct{})), io.EOF) || p.Was == nil || p.Value == nil {
		deny(w, "Include the new value and the value you reviewed.", 400)
		return p, false
	}
	return p, true
}

func plainSettingsUpdateHandler(cs *store.ConfigStore, _ *fleet.DatabaseManager,
	controller *config.ConfigController, _ configBaseSource) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := UserFromContext(r.Context())
		_, scoped := visibleDatabasesFrom(r.Context())
		if u == nil || u.ID <= 0 || u.Role != "admin" || scoped || earned.CheckHumanApprover(cardApprover(r)) != nil {
			deny(w, "Sign in as an administrator to change settings.", 403)
			return
		}
		key := r.PathValue("key")
		path := plainKeys[key]
		db := r.URL.Query()["database"]
		if path == "" || len(db) != 1 || db[0] != "all" {
			deny(w, "Choose all databases to change this shared setting.", 400)
			return
		}
		if controller == nil || cs == nil {
			deny(w, "These settings are read only.", 403)
			return
		}
		edit, ok := decodePlainEdit(w, r)
		if !ok {
			return
		}
		snap := controller.Desired()
		if snap.Config == nil {
			deny(w, "Could not load the current settings.", 503)
			return
		}
		if key == "ai_limit" && !snap.Config.LLM.UseDailyTokens {
			deny(w, "The configuration file sets individual AI budgets.", 409)
			return
		}
		if snap.Config.IsExplicit(path) {
			denyCode(w, "Set in the configuration file.", "set_in_file", 409)
			return
		}
		if edit.Was != plainValues(snap.Config)[key] {
			denyCode(w, "This value changed. Refresh and review it again.", "content_changed", 409)
			return
		}
		value, err := plainChange(key, edit.Value)
		if err != nil {
			message := strings.TrimSuffix(err.Error(), ".") + "."
			if errors.Is(err, errInvalidPlainSetting) {
				message = "Check the value and try again."
			}
			deny(w, message, 400)
			return
		}
		body := map[string]any{path: value, "expected_generation": float64(snap.Generation)}
		applyControlledGlobalConfig(w, r, cs, controller, body, u.ID)
	}
}
