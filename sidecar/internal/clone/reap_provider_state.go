package clone

import (
	"context"
	"errors"
	"strings"
)

// Only an exact provider GET can distinguish missing from mismatched
// ownership. Finder alone cannot. No public adapter method is required.
type cleanupReader interface {
	cleanupState(ctx context.Context, name, ref string) (string, error)
}

const (
	cleanupAbsent        = "absent"
	cleanupPresent       = "present"
	cleanupDeleting      = "deleting"
	cleanupConflict      = "identity_mismatch"
	cleanupUnknown       = "unavailable"
	cleanupPendingCreate = "pending_create"
)

func cleanupReaderFor(p Provider) cleanupReader {
	if snapshot, ok := p.(*SnapshotProvider); ok {
		reader, _ := snapshot.api.(cleanupReader)
		return reader
	}
	reader, _ := p.(cleanupReader)
	return reader
}

func inspectCleanup(ctx context.Context, reader cleanupReader, r Receipt) string {
	if reader == nil || ctx.Err() != nil || r.Ref == "" {
		return cleanupUnknown
	}
	if !matchesCleanupScope(reader, r) {
		return cleanupConflict
	}
	ctx, cancel := context.WithTimeout(ctx, cleanupProbeTimeout)
	defer cancel()
	state, err := reader.cleanupState(ctx, ResourceName(r), r.Ref)
	if err != nil || ctx.Err() != nil {
		return cleanupUnknown
	}
	switch state {
	case cleanupAbsent, cleanupPresent, cleanupDeleting, cleanupConflict, cleanupPendingCreate:
		return state
	default:
		return cleanupUnknown
	}
}

// Provider-generated scopes identify a cloud account, project, or region.
// The receipt store also supports opaque local namespaces. Those remain
// isolated by deployment, adapter and exact scope in the SQL claim.
func matchesCleanupScope(reader cleanupReader, r Receipt) bool {
	var adapter string
	switch reader.(type) {
	case *AzureRestoreAPI:
		adapter = AzureRestoreAdapter
	case *CloudSQLCloneAPI:
		adapter = CloudSQLCloneAdapter
	case *AlloyDBRestoreAPI:
		adapter = AlloyDBRestoreAdapter
	case *RDSRestoreAPI:
		adapter = RDSRestoreAdapter
	case *AuroraCloneProvider:
		adapter = AuroraAdapter
	case *NeonBranchProvider:
		adapter = NeonAdapter
	default:
		return true
	}
	if adapter != r.Adapter {
		return false
	}
	for _, prefix := range []string{"gcp/", "aws/", "azure/", "projects/"} {
		if strings.HasPrefix(r.Scope, prefix) {
			scope, ok := reader.(interface{ TargetScope() string })
			return ok && r.Scope == scope.TargetScope()
		}
	}
	return true
}

// The name-backed providers can verify an exact identity even when a
// legacy name lookup hides a resource with the wrong ownership tag.
// Neon only supplies an exact ID after the branch has been found.
func verifyMissingName(ctx context.Context, p Provider, r Receipt) error {
	reader := cleanupReaderFor(p)
	switch reader.(type) {
	case *AuroraCloneProvider, *CloudSQLCloneAPI, *RDSRestoreAPI:
		r.Ref = ResourceName(r)
		switch inspectCleanup(ctx, reader, r) {
		case cleanupAbsent:
			return nil
		case cleanupUnknown:
			return errCleanupRead
		default:
			return errCleanupIdentity
		}
	}
	return nil
}

func providerState(err, missing error, owned bool, status string) (string, error) {
	switch {
	case errors.Is(err, missing):
		return cleanupAbsent, nil
	case err != nil:
		return cleanupUnknown, err
	case !owned:
		return cleanupConflict, nil
	case status == "":
		return cleanupUnknown, nil
	case strings.EqualFold(status, "deleting") || status == "Dropping" || status == "PENDING_DELETE":
		return cleanupDeleting, nil
	default:
		return cleanupPresent, nil
	}
}

func (a *RDSRestoreAPI) cleanupState(ctx context.Context, name, ref string) (string, error) {
	if name != ref || !auroraOwnedName.MatchString(name) {
		return cleanupConflict, nil
	}
	api, err := a.client(ctx)
	if err != nil {
		return cleanupUnknown, err
	}
	in, err := api.DescribeInstance(ctx, ref)
	owned := in.ID == ref && in.Tags[AuroraReceiptTag] == name && !in.DeletionProtection
	return providerState(err, ErrRDSNotFound, owned, in.Status)
}

func (p *AuroraCloneProvider) cleanupState(ctx context.Context, name, ref string) (string, error) {
	if name != ref || !auroraOwnedName.MatchString(name) {
		return cleanupConflict, nil
	}
	api, err := p.client(ctx)
	if err != nil {
		return cleanupUnknown, err
	}
	c, err := api.DescribeCluster(ctx, ref)
	owned := c.ID == ref && c.Tags[AuroraReceiptTag] == name && !c.DeletionProtection
	return providerState(err, ErrAuroraNotFound, owned, c.Status)
}

func (a *CloudSQLCloneAPI) cleanupState(ctx context.Context, name, ref string) (string, error) {
	if name != ref || checkCloneName(name, "not inspected") != nil {
		return cleanupConflict, nil
	}
	api, err := a.client(ctx)
	if err != nil {
		return cleanupUnknown, err
	}
	in, err := api.GetInstance(ctx, ref)
	label, labelled := in.Settings.UserLabels[CloudSQLReceiptLabel]
	if err == nil && !labelled && in.State == "PENDING_CREATE" {
		return cleanupPendingCreate, nil
	}
	owned := label == name && !in.Settings.DeletionProtectionEnabled
	return providerState(err, ErrCloudSQLNotFound, owned, in.State)
}

func (a *AlloyDBRestoreAPI) cleanupState(ctx context.Context, name, ref string) (string, error) {
	if name != ref || checkAlloyDBName(name, "not inspected") != nil {
		return cleanupConflict, nil
	}
	api, err := a.client(ctx)
	if err != nil {
		return cleanupUnknown, err
	}
	c, err := api.GetCluster(ctx, ref)
	return providerState(err, ErrAlloyDBNotFound, c.Labels[AlloyDBReceiptLabel] == name, c.State)
}

func (a *AzureRestoreAPI) cleanupState(ctx context.Context, name, ref string) (string, error) {
	if name != ref || checkAzureName(name, "not inspected") != nil {
		return cleanupConflict, nil
	}
	api, err := a.client(ctx)
	if err != nil {
		return cleanupUnknown, err
	}
	s, err := api.GetServer(ctx, ref)
	return providerState(err, ErrAzureNotFound, s.matchesReceipt(name), s.Props.State)
}

func (p *NeonBranchProvider) cleanupState(ctx context.Context, name, ref string) (string, error) {
	if !neonOwnedName.MatchString(name) || !neonBranchID.MatchString(ref) || len(ref) > 64 {
		return cleanupConflict, nil
	}
	if err := p.available(); err != nil {
		return cleanupUnknown, err
	}
	b, err := p.api.GetBranch(ctx, ref)
	owned := b.ID == ref && b.Name == name && !b.Default && !b.Protected
	return providerState(err, ErrNeonNotFound, owned, "branch")
}
