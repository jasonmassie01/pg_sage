package migration

import "strings"

// Bound catalog probes per command as for a multi-table DROP. One more
// name is enough to distinguish an exact fit from a truncated list.
const maxLockTargets = 8

type additionalLocks struct {
	targets   []DDLClassification
	truncated bool
}

func explicitLock(stmt string, names []scriptRelation, mode string) []DDLClassification {
	c := newClassification(catalogRule("ddl_lock_table"), stmt)
	c.LockLevel = mode
	c.SchemaName, c.TableName = names[0].schema, names[0].table
	if len(names) > 1 {
		locks := &additionalLocks{truncated: len(names) > maxLockTargets}
		for _, rel := range names[1:min(len(names), maxLockTargets)] {
			next := c
			next.SchemaName, next.TableName = rel.schema, rel.table
			// The statement-wide suggestion is already on the first lock.
			next.SafeAlternative = ""
			locks.targets = append(locks.targets, next)
		}
		c.otherLocks = locks
	}
	return []DDLClassification{c}
}

// A portable build reports evidence for ordinary complete lists. It still
// leaves the SQL unrecognized and never offers an executable rewrite.
func (t scriptTokens) portableLocks(stmt string) []DDLClassification {
	t.take("table")
	var names []scriptRelation
	for {
		t.take("only")
		rel := t.relation()
		if rel.table == "" {
			return nil
		}
		if len(names) <= maxLockTargets {
			names = append(names, rel)
		}
		t.take("*")
		if !t.take(",") {
			break
		}
	}
	if len(t) > 0 && t[len(t)-1] == "nowait" {
		t = t[:len(t)-1]
	}
	if len(t) == 0 {
		return explicitLock(stmt, names, lockAccessExclusive)
	}
	if !t.take("in") || len(t) < 2 || t[len(t)-1] != "mode" {
		return nil
	}
	mode := strings.ToUpper(strings.Join(t[:len(t)-1], " "))
	for _, valid := range lockModeNames {
		if mode == valid {
			return explicitLock(stmt, names, mode)
		}
	}
	return nil
}

func (t scriptTokens) portableLockEvidence(stmt string) []DDLClassification {
	if t.take("lock") {
		return t.portableLocks(stmt)
	}
	if !t.take("alter", "table") {
		return nil
	}
	t.take("if", "exists")
	t.take("only")
	rel := t.relation()
	t.take("*")
	if t.take("enable") {
		if !t.take("always") {
			t.take("replica")
		}
	} else if !t.take("disable") {
		return nil
	}
	if rel.table == "" || !t.take("trigger") || t.name() == "" || len(t) != 0 {
		return nil
	}
	c := newClassification(catalogRule("ddl_alter_writer_lock"), stmt)
	c.SchemaName, c.TableName = rel.schema, rel.table
	return []DDLClassification{c}
}
