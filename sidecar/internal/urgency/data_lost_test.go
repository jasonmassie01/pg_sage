package urgency

import "time"

// A contract for a future direct observation. Corruption, deletes and a
// failed backup in isolation cannot establish that data was just lost.
// DataLost is data that was removed a moment ago.
type DataLost struct{}

func (DataLost) judge(time.Time) result { return now("Data was just lost.") }
