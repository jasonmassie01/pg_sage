package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/store"
)

func configGlobalGetHandler(
	cs *store.ConfigStore, controller *config.ConfigController,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		desired := controller.Desired()
		responseCfg := desired.Config
		response := map[string]any{
			"desired_generation": desired.Generation,
			"active_generation":  controller.Active().Generation,
			"pending_restart":    controller.PendingRestart(),
			"pending":            pendingEntries(controller),
			"restart_supported":  restartSupported(),
			"restart_drain":      restartDrain.Status(),
			"last_resync_at":     lastResyncValue(controller),
		}
		merged, notes, err := cs.GlobalSettings(r.Context(), responseCfg)
		if err != nil {
			slog.Error("loading global config failed", "error", err)
			deny(w, "failed to load configuration", 500)
			return
		}
		markMaskedEntries(merged, responseCfg)
		markSkippedEntries(merged, responseCfg)
		response["mode"] = responseCfg.Mode
		response["databases"] = len(responseCfg.Databases)
		response["config"] = merged
		response["old_settings"] = notes
		response["masked_by_override"] = maskedResponse(responseCfg)
		response["skipped"] = skippedResponse(responseCfg)
		jsonResponse(w, response)
	}
}

func configReadOnlyGlobalGetHandler(
	controller *config.ConfigController,
) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		responseCfg, desired, active, pending := readOnlyConfigSnapshot(
			controller,
		)
		jsonResponse(w, map[string]any{
			"mode":               responseCfg.Mode,
			"databases":          len(responseCfg.Databases),
			"config":             store.ConfigReadModel(responseCfg),
			"old_settings":       responseCfg.OldSettings(),
			"desired_generation": desired,
			"active_generation":  active,
			"pending_restart":    pending,
			"pending":            pendingEntries(controller),
			"restart_supported":  restartSupported(),
			"restart_drain":      restartDrain.Status(),
			"read_only":          true,
			"write_guidance":     "edit the YAML file",
			"masked_by_override": maskedResponse(responseCfg),
			"skipped":            skippedResponse(responseCfg),
		})
	}
}

func configReadOnlyDBGetHandler(
	mgr *fleet.DatabaseManager, controller *config.ConfigController,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		dbID, err := strconv.Atoi(r.PathValue("id"))
		if err != nil || dbID < 1 {
			deny(w, "invalid database id", http.StatusBadRequest)
			return
		}
		if mgr == nil {
			deny(w, "fleet manager is unavailable",
				http.StatusServiceUnavailable)
			return
		}
		instance := mgr.GetInstanceByDatabaseID(dbID)
		if instance == nil {
			deny(w, "database not found", http.StatusNotFound)
			return
		}

		responseCfg, desired, active, pending := readOnlyConfigSnapshot(
			controller,
		)
		values := store.ConfigReadModel(responseCfg)
		addReadOnlyDatabasePolicy(values, instance, responseCfg)
		jsonResponse(w, map[string]any{
			"mode":               responseCfg.Mode,
			"databases":          len(responseCfg.Databases),
			"database_id":        dbID,
			"config":             values,
			"desired_generation": desired,
			"active_generation":  active,
			"pending_restart":    pending,
			"restart_supported":  restartSupported(),
			"restart_drain":      restartDrain.Status(),
			"read_only":          true,
			"write_guidance":     "edit the YAML file",
		})
	}
}

// addReadOnlyDatabasePolicy reports the database's running execution
// mode and trust level, falling back to its YAML and the global trust.
func addReadOnlyDatabasePolicy(
	values map[string]any, instance *fleet.DatabaseInstance, responseCfg *config.Config,
) {
	executionMode, trustLevel := instanceModeAndTrust(instance, responseCfg.Trust.Level)
	values["execution_mode"] = map[string]any{
		"value": executionMode, "source": store.SourceFileDefault,
	}
	values["trust.level"] = map[string]any{
		"value": trustLevel, "source": store.SourceFileDefault,
	}
}

func readOnlyConfigSnapshot(
	controller *config.ConfigController,
) (*config.Config, uint64, uint64, []string) {
	desired := controller.Desired()
	active := controller.Active()
	return desired.Config, desired.Generation, active.Generation,
		controller.PendingRestart()
}

func configGlobalPutHandler(
	cs *store.ConfigStore, controller *config.ConfigController,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r.Context())
		userID := 0
		if user != nil {
			userID = user.ID
		}

		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			deny(w, "invalid JSON", http.StatusBadRequest)
			return
		}

		if _, retired := body["execution_mode"]; retired {
			problem(w, r, "setting_retired", map[string]string{"instead": "Choose the database in Settings and set its permission"}, nil)
			return
		}
		applyControlledGlobalConfig(w, r, cs, controller, body, userID)
	}
}

func applyControlledGlobalConfig(
	w http.ResponseWriter, r *http.Request,
	cs *store.ConfigStore, controller *config.ConfigController,
	body map[string]any, userID int,
) {
	controlledGlobalConfig(w, r, cs, controller, body, userID, func(result config.ApplyResult) {
		jsonResponse(w, map[string]any{
			"status":             "updated",
			"desired_generation": result.DesiredGeneration,
			"active_generation":  result.ActiveGeneration,
			"applied":            result.Applied,
			"pending_restart":    result.PendingRestart,
			"component_status":   result.ComponentStatus,
			"warnings":           result.Warnings,
		})
	})
}

func controlledGlobalConfig(
	w http.ResponseWriter, r *http.Request,
	cs *store.ConfigStore, controller *config.ConfigController,
	body map[string]any, userID int, success func(config.ApplyResult),
) {
	expected, ok := configExpectedGeneration(body)
	if !ok {
		deny(w, "expected_generation is required",
			http.StatusPreconditionRequired)
		return
	}
	delete(body, "expected_generation")
	candidate := controller.Desired().Config
	if err := restoreWrittenGroups(r.Context(), cs, candidate, body); err != nil {
		internalError(w, r, "restore ignored settings", err)
		return
	}
	if retiredSetting(w, body) {
		return
	}
	writes, validationErrs := boundConfigWrites(body, candidate)
	if len(validationErrs) > 0 {
		deny(w, validationErrs[0], http.StatusBadRequest)
		return
	}
	for _, write := range writes {
		hotReload(candidate, write.Key, write.Value)
	}
	applyMaskedWrites(candidate, writes, userID, time.Now())
	result, err := controller.ApplyWithPersistence(
		r.Context(), expected, candidate,
		func(ctx context.Context, snapshot config.ConfigSnapshot) error {
			generation, persistErr := cs.SetOverridesCAS(
				ctx, writes, 0, userID, expected,
			)
			if persistErr == nil && generation != snapshot.Generation {
				return fmt.Errorf("durable generation %d, controller %d",
					generation, snapshot.Generation)
			}
			return persistErr
		},
	)
	if err != nil {
		writeControlledApplyError(w, r, controller, err)
		return
	}
	success(result)
}

func writeConfigApplyError(
	w http.ResponseWriter, r *http.Request, err error,
) {
	if errors.Is(err, config.ErrGenerationConflict) ||
		errors.Is(err, store.ErrConfigGenerationConflict) {
		deny(w, err.Error(), http.StatusConflict)
		return
	}
	if errors.Is(err, config.ErrInvalidCandidate) {
		problem(w, r, "setting_invalid",
			map[string]string{"why": config.PlainReason(err)}, err)
		return
	}
	internalError(w, r, "apply config generation", err)
}

func configGlobalDeleteHandler(
	cs *store.ConfigStore, base configBaseSource,
	controller *config.ConfigController,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("key")
		if key == "" || key == "execution_mode" {
			deny(w, "invalid config key",
				http.StatusBadRequest)
			return
		}
		if _, ok := store.AllowedConfigKeysSnapshot()[key]; !ok {
			deny(w, "invalid config key",
				http.StatusBadRequest)
			return
		}
		applyControlledGlobalDelete(w, r, cs, base, controller, key)
	}
}

func applyControlledGlobalDelete(
	w http.ResponseWriter, r *http.Request,
	cs *store.ConfigStore, base configBaseSource,
	controller *config.ConfigController, key string,
) {
	expected, err := strconv.ParseUint(
		r.URL.Query().Get("expected_generation"), 10, 64,
	)
	if err != nil || expected == 0 {
		deny(w, "expected_generation is required",
			http.StatusPreconditionRequired)
		return
	}
	candidate, ok := controlledDeleteCandidate(w, r, cs, base, key, controller)
	if !ok {
		return
	}
	result, err := controller.ApplyWithPersistence(
		r.Context(), expected, candidate,
		func(ctx context.Context, snapshot config.ConfigSnapshot) error {
			userID := 0
			if user := UserFromContext(r.Context()); user != nil {
				userID = user.ID
			}
			generation, persistErr := cs.DeleteOverrideCAS(
				ctx, key, 0, userID, expected,
			)
			if persistErr == nil && generation != snapshot.Generation {
				return fmt.Errorf("durable generation %d, controller %d",
					generation, snapshot.Generation)
			}
			return persistErr
		},
	)
	if err != nil {
		writeControlledApplyError(w, r, controller, err)
		return
	}
	jsonResponse(w, map[string]any{
		"status":             "deleted",
		"desired_generation": result.DesiredGeneration,
		"active_generation":  result.ActiveGeneration,
		"pending_restart":    result.PendingRestart,
		"warnings":           result.Warnings,
	})
}

// globalCandidateWithoutOverride rebuilds the desired config from the
// current file base plus every override except omittedKey (G5-B03). Stored
// groups that check refuses are left out, as at the start (RUN-01).
func globalCandidateWithoutOverride(
	ctx context.Context, cs *store.ConfigStore,
	base configBaseSource, omittedKey string, check func(*config.Config) error,
) (*config.Config, error) {
	candidate, err := base()
	if err != nil {
		return nil, err
	}
	overrides, err := cs.GetOverrides(ctx, 0)
	if err != nil {
		return nil, err
	}
	kept := make([]store.ConfigOverride, 0, len(overrides))
	for _, override := range overrides {
		if override.Key != omittedKey {
			kept = append(kept, override)
		}
	}
	if _, err := ReplayValidOverrides(candidate, kept, check, warnStoredOverride); err != nil {
		return nil, fmt.Errorf("%w: %w", config.ErrInvalidCandidate, err)
	}
	return candidate, nil
}

func warnStoredOverride(msg string) { slog.Warn(msg) }

func retiredSetting(w http.ResponseWriter, body map[string]any) bool {
	for key := range body {
		if config.SettingRetired(key) {
			denyCode(w, key+" is no longer used. Remove the key from settings.",
				"setting_retired", http.StatusBadRequest)
			return true
		}
	}
	return false
}
