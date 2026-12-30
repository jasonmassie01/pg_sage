package upgradecheck

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

const clusterSettingsKey = "cluster_settings"
const clusterSettingsTitle = "Settings in other databases"

// ClusterSettings describes sibling defaults and the reach of routine checks.
// A known restore blocker and incomplete coverage can coexist. The current
// database's own settings and routine findings remain in U6.
type ClusterSettings struct {
	Status            Status         `json:"status"`
	Incomplete        bool           `json:"incomplete"`
	Reason            string         `json:"reason"`
	DatabasesRequired *int           `json:"databases_required"`
	RoutinesChecked   int            `json:"databases_checked_for_routines"`
	DefaultsComplete  bool           `json:"defaults_complete"`
	Total             int            `json:"total"`
	Rows              []SettingCount `json:"rows"`
}

// SettingCount aggregates database defaults without disclosing sibling names or values.
type SettingCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// PG14 initdb records the generated template0 OID in datlastsysoid.
// PG15 removed that column and reserved OID 4. Keep both reads in sync
// without referencing a missing column on a newer server.
func upgradeDatabaseSQL(major int) string {
	const stock = `NOT (d.datname = 'template0' AND d.datistemplate
 AND NOT d.datallowconn AND d.oid = `
	if major == 14 {
		return stock + `d.datlastsysoid)`
	}
	return stock + `4)`
}

// A missing current database cannot establish a denominator.
const clusterInventorySQL = Tag + `SELECT count(*) FROM pg_catalog.pg_database d
 WHERE `
const currentDatabaseRequired = `
 HAVING count(*) FILTER (WHERE d.datname = pg_catalog.current_database()) = 1`

// Only database-wide defaults outside the connected database. Group first,
// with at most one row per applicable setting regardless of the fleet size.
const siblingDefaultsSQL = Tag + `WITH settings(name, value) AS (
 SELECT pg_catalog.lower(pg_catalog.split_part(v.raw, '=', 1)),
        pg_catalog.split_part(v.raw, '=', 2)
 FROM pg_catalog.pg_db_role_setting s
 JOIN pg_catalog.pg_database d ON d.oid = s.setdatabase
 CROSS JOIN LATERAL pg_catalog.unnest(s.setconfig) v(raw)
 WHERE s.setrole = 0 AND d.datname <> pg_catalog.current_database()
 AND `
const siblingCountsSQL = `
)
SELECT name, count(*) FROM settings
WHERE ` + incompatibleSetting + `
GROUP BY name ORDER BY name COLLATE "C" LIMIT $1`

func clusterSettings(ctx context.Context, tx pgx.Tx, in input, rep Report) *ClusterSettings {
	if in.target.Method != PGUpgrade || in.target.Major != 19 ||
		in.src.major < 14 || in.src.major >= 19 {
		return nil
	}
	out := &ClusterSettings{Rows: []SettingCount{}}
	if c, ok := rep.Check("U6"); ok && c.routinesRead {
		out.RoutinesChecked = 1
	}
	filter := upgradeDatabaseSQL(in.src.major)
	var n int
	err := catalogread.InSavepoint(ctx, tx, func(sp pgx.Tx) error {
		return sp.QueryRow(ctx, clusterInventorySQL+filter+currentDatabaseRequired).Scan(&n)
	})
	if err == nil && n > 0 {
		out.DatabasesRequired = &n
	}
	names, _ := settingTargets(in)
	out.readDefaults(ctx, tx, filter, names)
	out.summarize()
	return out
}

func (c *ClusterSettings) readDefaults(ctx context.Context, tx pgx.Tx, filter string,
	names []string) {
	var counts []SettingCount
	err := catalogread.InSavepoint(ctx, tx, func(sp pgx.Tx) error {
		rows, err := sp.Query(ctx, siblingDefaultsSQL+filter+siblingCountsSQL, len(names), names)
		if err != nil {
			return err
		}
		counts, err = pgx.CollectRows(rows, pgx.RowToStructByPos[SettingCount])
		return err
	})
	if err != nil {
		return // summarize reports this independent gap even if the inventory succeeded.
	}
	c.DefaultsComplete = true
	c.Rows = append(c.Rows, counts...)
	for _, row := range counts {
		c.Total += row.Count
	}
}

func (c *ClusterSettings) covered() bool {
	return c.DefaultsComplete && c.DatabasesRequired != nil &&
		*c.DatabasesRequired == 1 && c.RoutinesChecked == 1
}

func (c *ClusterSettings) summarize() {
	c.Status, c.Incomplete = Pass, !c.covered()
	c.Reason = "pg_upgrade upgrades every database on this server."
	if c.Incomplete {
		c.Status = Unknown
	}
	if c.Total > 0 {
		c.Status = Block
		names := make([]string, 0, len(c.Rows))
		for _, row := range c.Rows {
			names = append(names, row.Name)
		}
		c.Reason += " Defaults in other databases can stop restore. Review and replace " +
			strings.Join(names, ", ") + " before rehearsing on a full copy."
	}
	if !c.DefaultsComplete {
		c.Reason += " Check database defaults in the other databases manually."
	}
	if c.DatabasesRequired == nil {
		c.Reason += " Verify the database list and check routine settings in every database."
	} else if c.RoutinesChecked < *c.DatabasesRequired {
		c.Reason += fmt.Sprintf(" Routine settings checked in %d of %d databases."+
			" Check the remaining databases before upgrading.", c.RoutinesChecked,
			*c.DatabasesRequired)
	}
}

// A complete check can still find a blocker. Require the grouped counts
// to support the reported total before accepting either complete result.
func (c *ClusterSettings) complete() bool {
	if c.Incomplete || !c.covered() || c.Reason == "" || c.Rows == nil {
		return false
	}
	if c.Total == 0 {
		return c.Status == Pass && len(c.Rows) == 0
	}
	if c.Status != Block || c.Total < 0 {
		return false
	}
	remaining, previous := c.Total, ""
	for _, row := range c.Rows {
		if row.Name <= previous || row.Count <= 0 || row.Count > remaining {
			return false
		}
		remaining, previous = remaining-row.Count, row.Name
	}
	return remaining == 0
}

func (c *ClusterSettings) addTo(out *BlockerSection) {
	if c == nil {
		return
	}
	if c.Status == Block {
		out.Items = append(out.Items, Blocker{Check: clusterSettingsKey,
			Title: clusterSettingsTitle, Reason: c.Reason, Total: c.Total})
	}
	if !c.complete() {
		out.Unknown = append(out.Unknown, clusterSettingsKey)
	}
}

func unknownCheckNames(keys []string) string {
	return strings.NewReplacer(clusterSettingsKey, "settings in other databases",
		objects19Key, "PostgreSQL 19 object conflicts").Replace(strings.Join(keys, ", "))
}

func (c ClusterSettings) dailyCheck() Check {
	out := Check{ID: clusterSettingsKey, Title: clusterSettingsTitle,
		Status: c.Status, Reason: c.Reason, Total: c.Total, Incomplete: c.Incomplete,
		Totals: make(map[string]int, len(c.Rows))}
	for _, row := range c.Rows {
		out.Totals[row.Name] = row.Count
		out.Rows = append(out.Rows, Row{"name": row.Name, "count": strconv.Itoa(row.Count)})
	}
	return out
}
