package permission

// Display returns the last confirmed permission for a status page. Execution
// must still call Read to check the live identity and current permission.
func (s *Store) Display() Record {
	if s != nil {
		if r := s.display.Load(); r != nil {
			return *r
		}
	}
	return Record{Level: Watch}
}

func (s *Store) remember(r Record) {
	if r.Database != s.name || !r.Level.Valid() || r.Version < 1 {
		return
	}
	// The status projection needs neither the operator nor the server identity.
	next := &Record{Database: r.Database, Version: r.Version, Level: r.Level, Source: r.Source}
	for {
		old := s.display.Load()
		if old != nil && (old.Version > r.Version ||
			old.Version == r.Version && old.Level == r.Level && old.Source == r.Source) {
			return
		}
		if s.display.CompareAndSwap(old, next) {
			return
		}
	}
}
