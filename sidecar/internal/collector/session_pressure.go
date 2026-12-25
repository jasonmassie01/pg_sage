package collector

import "context"

// SessionPressure counts server slots, while naming an application only
// when its sessions are visible in the monitored database.
type SessionPressure struct {
	Used, Usable, Waiting, LeftOpen int
	Owner                           string
}

const pressureSQL = sageTag + `
 WITH clients AS MATERIALIZED (
 SELECT application_name,state,wait_event_type,
 datname=current_database() AND COALESCE(application_name,'') NOT ILIKE '%pg_sage%' AS mine
 FROM pg_catalog.pg_stat_activity WHERE backend_type='client backend'
 ), held AS (
 SELECT application_name,count(*) AS n FROM clients
 WHERE mine AND state LIKE 'idle in transaction%' AND application_name<>''
 GROUP BY application_name ORDER BY n DESC,application_name LIMIT 1)
 SELECT count(*)::int, current_setting('max_connections')::int
 - current_setting('superuser_reserved_connections')::int
 - COALESCE(current_setting('reserved_connections',true)::int,0),
 count(*) FILTER(WHERE mine AND wait_event_type='Lock')::int,
 COALESCE((SELECT n FROM held),0)::int,
 COALESCE((SELECT application_name FROM held),'')
 FROM clients`

func (c *Collector) readPressure(ctx context.Context, s *SystemStats) {
	var p SessionPressure
	err := c.catalogQueryRow(ctx, pressureSQL).Scan(&p.Used, &p.Usable, &p.Waiting, &p.LeftOpen, &p.Owner)
	if err != nil {
		c.logFn("WARN", "collector: usable connection count unavailable: %v", err)
		return
	}
	if p.Usable > 0 {
		s.Pressure = &p
	}
}
