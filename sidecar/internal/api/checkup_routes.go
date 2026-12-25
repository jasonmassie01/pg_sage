package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/backup"
	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/checkup"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/firstlook"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/schema/lint"
)

type checkupRoutes struct {
	mgr    *fleet.DatabaseManager
	drills drillReads
	runs   checkup.Runs
}

func registerCheckupRoutes(mux *http.ServeMux, mgr *fleet.DatabaseManager, d drillReads) {
	c := &checkupRoutes{mgr: mgr, drills: d}
	route(mux, "GET /api/v1/databases/{db}/checkup", gateViewer, http.HandlerFunc(c.handle))
	routeDB(mux, "POST /api/v1/databases/{db}/checkup/run", gateOperator, pathDB,
		http.HandlerFunc(c.handle))
}

func (c *checkupRoutes) handle(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("db")
	w.Header().Set("Cache-Control", "private, no-store")
	if c.mgr == nil || name == "" || name == "all" || c.mgr.GetInstance(name) == nil {
		deny(w, "Choose one registered database.", http.StatusNotFound)
		return
	}
	inst := c.mgr.GetInstance(name)
	if inst == nil {
		deny(w, "The database changed. Reload the page.", 409)
		return
	}
	key := fmt.Sprintf("%s/%p", name, inst)
	if r.Method == http.MethodPost {
		if !emptyReviewRequest(r) {
			deny(w, "Send an empty request.", 400)
			return
		}
		if inst.Pool == nil || inst.Analyzer == nil {
			deny(w, "Reconnect this database before checking again.", 503)
			return
		}
		run := c.runs.Start(key, time.Now().UTC(), func(ctx context.Context) error {
			return c.refresh(ctx, inst)
		})
		jsonResponse(w, run)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	out := c.report(ctx, inst)
	out.Run = c.runs.Latest(key)
	out.Running = out.Run.Running
	jsonResponse(w, out)
}

func (c *checkupRoutes) report(ctx context.Context, inst *fleet.DatabaseInstance) checkup.Report {
	in := checkup.Input{Now: time.Now().UTC()}
	if inst.Pool == nil || !inst.SnapshotStatus().Connected {
		in.Offline = true
		return checkup.Build(in)
	}
	receipts, err := checkup.Latest(ctx, inst.Pool, inst.Name)
	if err != nil {
		slog.Warn("read check-up history", "database", inst.Name, "error", err)
	}
	in.Receipts = receipts
	if err = c.live(ctx, inst, &in); err != nil {
		slog.Warn("incomplete check-up", "database", inst.Name, "error", err)
		in.Incomplete = true
		return checkup.Build(in)
	}
	report := checkup.Build(in)
	report.Since, err = checkup.Since(ctx, inst.Pool, inst.Name, in)
	if err != nil {
		slog.Warn("compare check-ups", "database", inst.Name, "error", err)
	}
	return report
}

func (c *checkupRoutes) live(ctx context.Context, inst *fleet.DatabaseInstance, in *checkup.Input) error {
	err := checkup.Cycle(ctx, inst.Pool, inst.Name, in)
	records := collectCases(ctx, c.mgr, inst.Name)
	if len(records.Unavailable) > 0 || len(records.Truncated) > 0 {
		err = errors.Join(err, errors.New("incomplete issue list"))
	}
	for _, row := range records.Cases {
		if row.DatabaseName != inst.Name {
			continue
		}
		cat, _, _ := issueParts(row)
		item := issueCard(row)
		in.Issues = append(in.Issues, checkup.Issue{ID: item.ID, Title: item.Title, Category: cat,
			Note: string(item.Urgency) == "note", Aside: string(row.State) == "suppressed"})
	}
	in.Backup = backup.State{State: "unchecked", Text: "Backup records are unavailable."}
	if s, err := backupStore(ctx, inst); err == nil {
		if answer, err := s.Read(ctx); err == nil {
			in.Backup = c.drills.backupView(ctx, bindCardRegistration(inst), answer, false, in.Now).State
		}
	}
	platform := inst.SnapshotStatus().Capabilities.Provider
	if platform == "self_managed" || platform == "self-managed" {
		in.Receipts["backup_settings"] = checkup.Receipt{State: "not_possible_here", At: in.Now,
			Expires: in.Now.Add(24 * time.Hour)}
	}
	return err
}

// Refresh only bounded local checks. No model calls or restore jobs.
func (c *checkupRoutes) refresh(ctx context.Context, inst *fleet.DatabaseInstance) error {
	if c.mgr.GetInstance(inst.Name) != inst {
		return errors.New("database registration changed")
	}
	if err := inst.Analyzer.CheckAgain(ctx); err != nil {
		return err
	}
	if inst.FirstLookRecheck != nil {
		if _, err := inst.FirstLookRecheck(ctx); err != nil {
			return fmt.Errorf("first look: %w", err)
		}
	}
	loader := &rubric.DBLoader{Pool: inst.Pool, Database: inst.Name,
		Provider: inst.SnapshotStatus().Capabilities.Provider}
	if cfg := c.drills.cfg; cfg != nil {
		config.RLockForHotReload()
		settings, safety := cfg.SchemaLint, cfg.Safety
		config.RUnlockForHotReload()
		loader.LintDisabled = settings.DisabledRules
		if settings.Enabled {
			var version int
			if err := inst.Pool.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").
				Scan(&version); err != nil {
				return err
			}
			scanner := lint.New(inst.Pool, &settings, version, func(level, msg string, args ...any) {
				slog.Debug("schema check", "level", level, "detail", fmt.Sprintf(msg, args...))
			})
			scanner.SetCatalogReadTimeouts(catalogread.FromSafety(safety))
			loader.Lint = scanner
		}
	}
	input, err := loader.Load(ctx)
	if err != nil {
		slog.Warn("some check-up probes unavailable", "database", inst.Name, "error", err)
	}
	results := rubric.Evaluate(rubric.V1(), input)
	return c.capture(ctx, inst, results, input.FirstLook.Report.FinishedAt)
}

func (c *checkupRoutes) capture(ctx context.Context, inst *fleet.DatabaseInstance,
	results []rubric.CheckResult, first time.Time) error {
	now := time.Now().UTC()
	in := checkup.Input{Now: now, Receipts: checkup.Probes(results, now, first)}
	if err := c.live(ctx, inst, &in); err != nil {
		return err
	}
	if c.mgr.GetInstance(inst.Name) != inst {
		return errors.New("registration changed during check-up")
	}
	return checkup.Save(ctx, inst.Pool, inst.Name, in)
}

func checkupService(mgr *fleet.DatabaseManager, cfg *config.Config, control *pgxpool.Pool) *checkupRoutes {
	return &checkupRoutes{mgr: mgr, drills: drillReads{cfg: cfg,
		results: func(string) *pgxpool.Pool { return control }}}
}

func CaptureCheckup(ctx context.Context, mgr *fleet.DatabaseManager, cfg *config.Config,
	control *pgxpool.Pool, db string, pool *pgxpool.Pool, grade rubric.Grade) error {
	if mgr == nil {
		return errors.New("check-up registration unavailable")
	}
	inst := mgr.GetInstance(db)
	if inst == nil || inst.Pool != pool {
		return errors.New("check-up registration changed")
	}
	var checks []rubric.CheckResult
	for _, d := range grade.Dimensions {
		checks = append(checks, d.Checks...)
	}
	report, _, err := firstlook.NewStore(pool).Latest(ctx, db)
	first := report.FinishedAt
	if err != nil {
		return err
	}
	return checkupService(mgr, cfg, control).capture(ctx, inst, checks, first)
}

// CurrentCheckup uses exactly the same database and backup registration as
// the human-facing view. The caller has already bound its database scope.
func CurrentCheckup(ctx context.Context, mgr *fleet.DatabaseManager, cfg *config.Config,
	control *pgxpool.Pool, name string) (checkup.Report, error) {
	if mgr == nil || name == "" || name == "all" {
		return checkup.Report{}, errNoDatabasePool
	}
	inst := mgr.GetInstance(name)
	if inst == nil {
		return checkup.Report{}, errNoDatabasePool
	}
	report := checkupService(mgr, cfg, control).report(ctx, inst)
	if mgr.GetInstance(name) != inst {
		return checkup.Report{}, errNoDatabasePool
	}
	return report, nil
}
