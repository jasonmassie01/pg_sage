package api

import "github.com/pg-sage/sidecar/internal/store"

const missingChangePassword = "Enter the password for the change role, or remove that role."

// Never send a saved password to an edited destination. An edited preview
// tests an action credential only when explicitly supplied. A save must
// also account for a stored action role, unless the operator removes it.
func credentialProblem(q dbCreateRequest, old store.DatabaseRecord, save bool) string {
	changed := !sameManagedHost(q.Host, old.Host) || q.Port != old.Port ||
		q.DatabaseName != old.DatabaseName || q.SSLMode != old.SSLMode
	if (changed || old.Username != q.Username) && q.Password == "" {
		return "Enter the password for the new database connection."
	}
	if !save {
		return ""
	}
	actionRole := old.ActionUsername
	if q.ActionUsername != nil {
		actionRole = *q.ActionUsername
	}
	if actionRole != "" && (changed || actionRole != old.ActionUsername) && q.ActionPassword == "" {
		return missingChangePassword
	}
	return ""
}
