package executor

import (
	"fmt"
	"strings"
)

// RejectSignalRollback keeps recovery independent from incident response.
// SELECT can be a valid forward signal in its own workflow. It cannot undo
// an earlier change and a stored process number cannot identify a session.
func RejectSignalRollback(sql string) error {
	stmt := strings.ToUpper(normalizeSQLText(sql))
	if strings.HasPrefix(stmt, "SELECT ") && isBackendSignalType(ActionTypeForSQL(stmt)) {
		return fmt.Errorf("%w: a session signal cannot undo a database change", ErrDisallowedSQL)
	}
	return nil
}
