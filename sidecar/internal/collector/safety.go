package collector

import "context"

type SafetySettings struct {
	Fsync, FullPageWrites, Cleanup bool
	ChecksumFailures               *int64
	VacuumThreshold, VacuumCap     int64
	VacuumScale                    float64
}

const safetySQL = sageTag + `
SELECT current_setting('fsync')::boolean,
       current_setting('full_page_writes')::boolean,
       current_setting('autovacuum')::boolean,
       checksum_failures,
       current_setting('autovacuum_vacuum_threshold')::bigint,
       COALESCE(current_setting('autovacuum_vacuum_max_threshold',true)::bigint,-1),
       current_setting('autovacuum_vacuum_scale_factor')::float8,
       pg_size_bytes(current_setting('max_wal_size'))
  FROM pg_catalog.pg_stat_database WHERE datname=current_database()`

func (c *Collector) readSafety(ctx context.Context, s *SystemStats) {
	var x SafetySettings
	err := c.catalogQueryRow(ctx, safetySQL).Scan(&x.Fsync, &x.FullPageWrites, &x.Cleanup,
		&x.ChecksumFailures, &x.VacuumThreshold, &x.VacuumCap, &x.VacuumScale, &s.MaxWALBytes)
	if err != nil {
		c.logFn("WARN", "collector: safety settings unavailable: %v", err)
		return
	}
	s.Safety = &x
}

// Read only presence. pg_stats values can include private application data.
const studiedSQL = sageTag + `
SELECT DISTINCT schemaname,tablename FROM pg_catalog.pg_stats
 WHERE schemaname NOT IN ('pg_catalog','information_schema','sage','google_ml')
 AND NOT inherited`

func (c *Collector) markStoredStatistics(ctx context.Context, tables []TableStats) {
	visible := make(map[[2]string]int)
	for i, t := range tables {
		n, known := t.Rows()
		if t.Relkind == "p" || known && n < 10000 {
			continue
		}
		if !t.Readable || t.Restricted {
			tables[i].StatsState = "no_right"
			continue
		}
		tables[i].StatsState = "unknown"
		visible[[2]string{t.SchemaName, t.RelName}] = i
	}
	if len(visible) == 0 {
		return
	}
	rows, err := c.catalogQuery(ctx, studiedSQL)
	if err != nil {
		c.logFn("WARN", "collector: could not check planner statistics: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var key [2]string
		if err := rows.Scan(&key[0], &key[1]); err != nil {
			c.logFn("WARN", "collector: planner statistics row: %v", err)
			return
		}
		if i, ok := visible[key]; ok {
			tables[i].StatsState = "present"
			delete(visible, key)
		}
	}
	if err := rows.Err(); err != nil {
		c.logFn("WARN", "collector: partial planner statistics read: %v", err)
		return
	}
	for _, i := range visible {
		tables[i].StatsState = "absent"
	}
}
