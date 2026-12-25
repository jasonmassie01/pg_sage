package executor

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	prov "github.com/pg-sage/sidecar/internal/provider"
)

var (
	ErrManagedConfigAdapterUnavailable = errors.New("managed config adapter unavailable")
	ErrManagedConfigNotEffective       = errors.New("managed config is not effective")
	ErrManagedConfigUnsupported        = errors.New("managed parameter is provider-controlled")
)

type ManagedConfigMechanism string

const (
	ManagedParameterGroup  ManagedConfigMechanism = "parameter_group"
	ManagedDatabaseFlag    ManagedConfigMechanism = "database_flag"
	ManagedServerParameter ManagedConfigMechanism = "server_parameter"
	ManagedProviderConfig  ManagedConfigMechanism = "provider_config"
)

var ErrManagedParameterChanged = errors.New("provider parameter changed since approval")

// ErrManagedNotSubmitted marks an adapter refusal before it sent any write
// (a read, a validation or a credential failure): the provider is
// unchanged, so the action failed rather than ended with an unknown result.
var ErrManagedNotSubmitted = errors.New("provider parameter change was not submitted")

// ManagedParameterPrior separates the current provider value, its origin
// and the inherited default. The provider must recheck before submitting.
type ManagedParameterPrior struct {
	Value          string `json:"value"`
	Default        string `json:"default"`
	Unit           string `json:"unit"`
	Source         string `json:"source"`
	Dynamic        bool   `json:"dynamic"`
	ReadOnly       bool   `json:"read_only"`
	PendingRestart bool   `json:"pending_restart"`
}

type parameterReader interface {
	ReadParameter(context.Context, ManagedConfigChange) (ManagedParameterPrior, error)
}

type parameterPriorKey struct{}

type ManagedConfigChange struct {
	Prior     *ManagedParameterPrior
	Provider  string
	Mechanism ManagedConfigMechanism
	Parameter string
	Value     string
	Reset     bool
}

type ManagedConfigResult struct {
	InEffect bool
	Note     string
}

// ManagedConfigAdapter applies one provider parameter. An error that
// proves no write was sent wraps ErrManagedNotSubmitted,
// ErrManagedConfigUnsupported or ErrManagedParameterChanged; any other
// error means the result is unknown.
type ManagedConfigAdapter interface {
	ApplyParameter(context.Context, ManagedConfigChange) (ManagedConfigResult, error)
}

// managedOutcome sorts a provider call's error for the action ledger. A
// refusal before any write is a failed action: only its message is kept,
// since a timeout that stopped a read is not an ambiguous write. A write
// not yet in effect is an executed change (its note says why). known is
// false when the provider's state is unknown and the attempt stays open.
func managedOutcome(err error) (recordErr error, known bool) {
	switch {
	case err == nil, errors.Is(err, ErrManagedConfigNotEffective):
		return nil, true
	case errors.Is(err, ErrManagedParameterChanged):
		return err, true
	case errors.Is(err, ErrManagedNotSubmitted), errors.Is(err, ErrManagedConfigUnsupported),
		errors.Is(err, ErrManagedConfigAdapterUnavailable):
		return errors.New(err.Error()), true
	}
	return nil, false
}

var managedConfigValuePattern = regexp.MustCompile(`^[0-9]+(?:[kKmMgGtT][bB])?$`)

func (e *Executor) applyManagedCustodianConfig(
	ctx context.Context, proposal CustodianProposal,
) (ManagedConfigResult, bool, error) {
	provider := strings.ToLower(strings.TrimSpace(e.cfg.CloudEnvironment))
	if !isManagedProvider(provider) || !isAlterSystem(proposal.SQL) {
		return ManagedConfigResult{}, false, nil
	}
	change, err := parseManagedConfigChange(provider, proposal.SQL)
	if err != nil {
		return ManagedConfigResult{}, true, fmt.Errorf("%w: %w", ErrManagedNotSubmitted, err)
	}
	if provider == "neon" || provider == "lakebase" || prov.Canonical(provider) == prov.CNPG {
		return ManagedConfigResult{}, true, fmt.Errorf("%w: %s",
			ErrManagedConfigUnsupported, managedConfigGuidance(provider, change.Parameter))
	}
	e.policyMu.RLock()
	adapter := e.managedConfig
	e.policyMu.RUnlock()
	if adapter == nil {
		return ManagedConfigResult{}, true, fmt.Errorf(
			"%w for provider %q", ErrManagedConfigAdapterUnavailable, provider)
	}
	if prior, ok := ctx.Value(parameterPriorKey{}).(ManagedParameterPrior); ok {
		change.Prior = &prior
	}
	result, err := adapter.ApplyParameter(ctx, change)
	if err != nil {
		return result, true, fmt.Errorf("apply provider parameter: %w", err)
	}
	if !result.InEffect {
		return result, true, fmt.Errorf("%w: %s", ErrManagedConfigNotEffective, result.Note)
	}
	return result, true, nil
}

func parseManagedConfigChange(provider, sql string) (ManagedConfigChange, error) {
	if err := ValidateExecutorSQL(sql); err != nil {
		return ManagedConfigChange{}, fmt.Errorf("validate managed config SQL: %w", err)
	}
	const prefix = "ALTER SYSTEM SET "
	trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(sql), ";"))
	if !strings.HasPrefix(strings.ToUpper(trimmed), prefix) {
		return ManagedConfigChange{}, fmt.Errorf("managed config requires ALTER SYSTEM SET")
	}
	assignment := strings.TrimSpace(trimmed[len(prefix):])
	parts := strings.SplitN(assignment, "=", 2)
	if len(parts) != 2 {
		return ManagedConfigChange{}, fmt.Errorf("managed config SET requires a value")
	}
	parameter := strings.ToLower(strings.TrimSpace(parts[0]))
	if parameter != "max_slot_wal_keep_size" {
		return ManagedConfigChange{}, fmt.Errorf("unsupported managed parameter %q", parameter)
	}
	if err := refuseGuidanceOnly(provider, parameter); err != nil {
		return ManagedConfigChange{}, err
	}
	value, err := parseManagedConfigValue(parts[1])
	if err != nil {
		return ManagedConfigChange{}, err
	}
	return ManagedConfigChange{
		Provider: provider, Mechanism: managedConfigMechanism(provider),
		Parameter: parameter, Value: value,
	}, nil
}

func parseManagedConfigValue(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) < 2 || raw[0] != '\'' || raw[len(raw)-1] != '\'' {
		return "", fmt.Errorf("managed config value must be a quoted literal")
	}
	value := raw[1 : len(raw)-1]
	if !managedConfigValuePattern.MatchString(value) {
		return "", fmt.Errorf("invalid managed config value %q", value)
	}
	digits := strings.TrimRight(value, "kKmMgGtTbB")
	amount, err := strconv.ParseUint(digits, 10, 64)
	if err != nil || amount == 0 {
		return "", fmt.Errorf("managed config value must be greater than zero")
	}
	return value, nil
}

func managedConfigMechanism(provider string) ManagedConfigMechanism {
	profile, _ := prov.Lookup(provider)
	switch profile.ConfigMechanism {
	case prov.ConfigTenant, prov.ConfigClusterSpec, prov.ConfigGuidanceOnly:
		return ManagedProviderConfig
	case prov.ConfigCloudSQLFlags, prov.ConfigAlloyDBFlags:
		return ManagedDatabaseFlag
	case prov.ConfigServerParameters:
		return ManagedServerParameter
	default:
		return ManagedParameterGroup
	}
}

// Block both the custodian's prior-state read and its write, even if an
// adapter was wired for another provider. Database GUCs use the same guard.
func refuseGuidanceOnly(provider, parameter string) error {
	profile, _ := prov.Lookup(provider)
	if profile.ConfigMechanism != prov.ConfigGuidanceOnly {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrManagedConfigUnsupported,
		managedConfigGuidance(provider, parameter))
}

func managedConfigGuidance(provider, parameter string) string {
	switch prov.Canonical(provider) {
	case prov.HorizonDB:
		return "Azure HorizonDB settings are guidance-only. Check whether " + parameter +
			" is editable in a custom parameter group for the target compute pool."
	case prov.Lakebase:
		return "Lakebase manages instance parameter " + parameter +
			"; ALTER SYSTEM and instance parameter changes are unavailable. " +
			"Only permitted session, database, or role settings can be changed through SQL"
	case prov.Neon:
		return "Neon controls instance parameter " + parameter +
			"; only permitted session, database, or role settings can be changed through SQL"
	case prov.Supabase:
		return "Supabase instance parameter " + parameter +
			" requires a supported Postgres config control through the Supabase API/CLI; " +
			"verify availability and effective state; ALTER SYSTEM is unavailable"
	case prov.AzureCosmos:
		return "Azure Cosmos DB for PostgreSQL: set " + parameter + " with `az cosmosdb " +
			"postgres configuration coordinator update --name " + parameter +
			" --value <value>`; ALTER SYSTEM is unavailable"
	case prov.CNPG:
		return "CloudNativePG: set " + parameter + " in the Cluster's " +
			"spec.postgresql.parameters (`kubectl patch cluster <cluster> -n <namespace> " +
			"--type merge`, or the GitOps repository that owns the Cluster); the operator " +
			"owns postgresql.conf and ALTER SYSTEM is disabled. pg_sage records it as a " +
			"managed-change proposal an operator approves and applies; it never patches " +
			"the Cluster"
	case prov.Azure:
		return "Azure Database for PostgreSQL: set " + parameter + " with `az postgres " +
			"flexible-server parameter set --resource-group <resource-group> --server-name " +
			"<server> --name " + parameter + " --value <value>`; pg_sage records it as a " +
			"managed-change proposal an operator approves and runs (it writes only the " +
			"WAL-slot cap over ARM); ALTER SYSTEM is unavailable"
	default:
		return "managed provider (" + provider + "): apply " + parameter +
			" via the provider parameter group / database flags; ALTER SYSTEM is unavailable"
	}
}
