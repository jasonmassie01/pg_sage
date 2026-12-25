package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/schema"
)

type member struct {
	Name                        string
	Reachable, HasRow, HasUsers bool
}

func chooseControl(members []member, pin string) (name string, wait []string, warn string) {
	var rows, users []string
	for _, m := range members {
		if !m.Reachable {
			wait = append(wait, m.Name)
			continue
		}
		if m.Name == pin {
			name = pin
		}
		if m.HasRow {
			rows = append(rows, m.Name)
		}
		if m.HasUsers {
			users = append(users, m.Name)
		}
	}
	switch {
	case pin != "":
		if name == "" {
			return "", []string{pin}, ""
		}
		if len(rows) > 1 || len(rows) == 1 && rows[0] != pin {
			warn = fmt.Sprintf("using pinned control %q, prior control found on %s",
				pin, strings.Join(rows, ", "))
		}
		return pin, nil, warn
	case len(rows) > 0:
		if len(rows) > 1 {
			warn = "multiple control identities on " + strings.Join(rows, ", ")
		}
		return rows[0], nil, warn
	case len(wait) > 0:
		return "", wait, ""
	case len(users) > 0:
		if len(users) > 1 {
			warn = "several databases contain logins: " + strings.Join(users, ", ")
		}
		return users[0], nil, warn
	case len(members) > 0:
		return members[0].Name, nil, ""
	default:
		return "", nil, ""
	}
}

type loginControl struct {
	db            *pgxpool.Pool
	name, install string
}

var loginDatabase atomic.Pointer[loginControl]

func markControl(ctx context.Context, p *pgxpool.Pool, name, mode string) error {
	ctx, done := context.WithTimeout(ctx, 10*time.Second)
	defer done()
	_, err := p.Exec(ctx, `INSERT INTO sage.control_identity(id,created_by)
		VALUES(1,$1) ON CONFLICT(id) DO NOTHING`, mode)
	if err != nil {
		return fmt.Errorf("mark control database: %w", err)
	}
	c := &loginControl{db: p, name: name}
	err = p.QueryRow(ctx, `SELECT install_id::text FROM sage.control_identity WHERE id=1`).
		Scan(&c.install)
	if err != nil {
		return fmt.Errorf("read control database identity: %w", err)
	}
	loginDatabase.Store(c)
	return nil
}

// Read only. A missing schema is normal on first install. A denied read
// is not an empty database. Never create an admin to work around it.
func inspectMember(db config.DatabaseConfig) member {
	m := member{Name: db.Name}
	p, err := openFleetPool(db)
	if err != nil {
		return m
	}
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var installed, users bool
	err = p.QueryRow(ctx, `SELECT to_regclass('sage.control_identity') IS NOT NULL,
		to_regclass('sage.users') IS NOT NULL`).Scan(&installed, &users)
	if err != nil {
		return m
	}
	if installed {
		err = p.QueryRow(ctx, `SELECT EXISTS(SELECT FROM sage.control_identity WHERE id=1)`).
			Scan(&m.HasRow)
		if err != nil {
			return m
		}
	}
	if users {
		err = p.QueryRow(ctx, `SELECT EXISTS(SELECT FROM sage.users)`).Scan(&m.HasUsers)
		if err != nil {
			return m
		}
	}
	m.Reachable = true
	return m
}

func inspectMembers(dbs []config.DatabaseConfig) []member {
	members := make([]member, len(dbs))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i, db := range dbs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			members[i] = inspectMember(db)
		}()
	}
	wg.Wait()
	return members
}

// The startup server remains available for liveness and reports not ready.
// No worker, account creation or configuration replay starts before choice.
func connectLoginDatabase() *pgxpool.Pool {
	watch := startupWatch{since: time.Now().UTC()}
	var nextLog time.Time
	for {
		members := inspectMembers(cfg.Databases)
		name, wait, warn := chooseControl(members, cfg.FleetLearning.ControlDatabase)
		if warn != "" {
			logWarn("fleet", "%s", warn)
		}
		for _, db := range cfg.Databases {
			if name == "" || db.Name != name {
				continue
			}
			p, err := openFleetPool(db)
			if err != nil {
				wait = []string{name}
				break
			}
			watch.stop()
			startupPage.waiting.Store(false)
			startupPage.preparing.Store(true)
			if err = schema.Bootstrap(context.Background(), p); err == nil {
				err = markControl(context.Background(), p, name, "fleet")
			}
			if err != nil {
				p.Close()
				waitOnNewerSchema(err)
				logError("fleet", "prepare login database %q: %v", name, err)
				os.Exit(1)
			}
			logInfo("fleet", "using %q for logins and settings", name)
			return p
		}
		for _, db := range cfg.Databases {
			if db.Name == cfg.FleetLearning.ControlDatabase {
				watch.wait(db.ConnString(), db.Name, nil)
			}
		}
		startupPage.away.Store(&watch.since)
		if time.Now().After(nextLog) {
			logWarn("fleet", "waiting for the login database. Unavailable: %s. "+
				"To choose one, set fleet_learning.control_database.", strings.Join(wait, ", "))
			nextLog = time.Now().Add(5 * time.Minute)
		}
		waitDuringStartup()
	}
}

func waitDuringStartup() {
	startupPage.waiting.Store(true)
	select {
	case <-sigCh:
		os.Exit(0)
	case <-time.After(10 * time.Second):
	}
}
