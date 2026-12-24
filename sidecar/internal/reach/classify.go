package reach

// Cause is safe to share with the operator. Raw driver errors can include
// addresses, DSNs, usernames and other values unsuitable for a public page.
type Cause string

const (
	Refused     Cause = "refused"
	Address     Cause = "address"
	Timeout     Cause = "timeout"
	Password    Cause = "password"
	Permission  Cause = "permission"
	Missing     Cause = "missing"
	Starting    Cause = "starting"
	Full        Cause = "full"
	Certificate Cause = "certificate"
	Unknown     Cause = "unknown"
)

func Classify(err error) Cause {
	switch Explain(err, Endpoint{}).Code {
	case "":
		return ""
	case "db_starting":
		return Starting
	case "password_refused":
		return Password
	case "machine_not_allowed", "tls_required":
		return Permission
	case "no_such_database":
		return Missing
	case "too_many_connections":
		return Full
	case "host_not_found", "no_route", "address_blocked":
		return Address
	case "tls_certificate", "tls_not_offered":
		return Certificate
	case "timeout":
		return Timeout
	case "refused", "refused_in_container":
		return Refused
	}
	return Unknown
}

func (c Cause) Sentence(name string) string {
	login := "pg_sage cannot sign in to " + name + ". Your app may still be working. "
	lost := "pg_sage cannot reach " + name + ". "
	switch c {
	case Password:
		return login + "Check the password pg_sage uses."
	case Permission:
		return login + "Check whether the server still lets pg_sage in."
	case Certificate:
		return login + "Check the server certificate."
	case Missing:
		return "pg_sage cannot find " + name + ". Check that the database still exists."
	case Starting:
		return lost + "Wait two minutes, then check the server."
	case Full:
		return name + " has no free connections. Check which apps are holding them."
	case Address:
		return lost + "Check the database address."
	case Timeout:
		return lost + "Check the server and the network path."
	}
	return lost + "Your app may be down too. Check that the server is running."
}

func (c Cause) Signal() string {
	switch c {
	case Full:
		return "connections_full"
	case Certificate, Permission, Password:
		return "cannot_sign_in"
	default:
		return "database_unreachable"
	}
}
