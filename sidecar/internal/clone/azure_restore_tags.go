package clone

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (r *azRestore) receiptTags() map[string]string {
	return map[string]string{
		AzureReceiptTag: r.name,
		AzureExpiresTag: strconv.FormatInt(r.expire.Unix(), 10),
	}
}

// A new process may first see a recovered receipt after the original
// create failed verification. Recheck the server identity on every lookup
// and again before deleting. Direct PUTs and legacy receipts have no stamp.
func (s azureServer) matchesReceipt(name string) bool {
	if s.Tags[AzureReceiptTag] != name {
		return false
	}
	for key, stamp := range s.Tags {
		if strings.EqualFold(key, AzureReceiptTag) && key != AzureReceiptTag {
			return false
		}
		if strings.EqualFold(key, AzureCreatedAtTag) &&
			(key != AzureCreatedAtTag || !s.matchesCreatedAt(stamp)) {
			return false
		}
	}
	return true
}

func (s azureServer) matchesCreatedAt(stamp string) bool {
	at := s.SystemData.CreatedAt
	if !at.IsZero() {
		return stamp == at.UTC().Format(time.RFC3339Nano)
	}
	// ARM can omit systemData after a DELETE. A Dropping server remains
	// visible, but cannot be handed out or sent another DELETE.
	if s.Props.State != "Dropping" {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, stamp)
	return err == nil && !t.IsZero() && stamp == t.UTC().Format(time.RFC3339Nano)
}

// Azure PITR can inherit only the source's tags. Only this in-flight restore
// can prove a fresh creation. FindByName and Destroy never attach missing tags.
func (r *azRestore) tagInheritedRestore(ctx context.Context, s azureServer) (azureServer, error) {
	if s.Props.State != "Ready" || !r.freshRestore(s) || !maps.Equal(s.Tags, r.src.server.Tags) {
		return azureServer{}, errors.New("no matching fresh restore with inherited tags")
	}
	for key := range s.Tags {
		if strings.EqualFold(key, AzureReceiptTag) || strings.EqualFold(key, AzureExpiresTag) ||
			strings.EqualFold(key, AzureCreatedAtTag) {
			return azureServer{}, errors.New("existing restore metadata")
		}
	}
	tags := r.receiptTags()
	tags[AzureCreatedAtTag] = s.SystemData.CreatedAt.UTC().Format(time.RFC3339Nano)
	if err := r.api.mergeTags(ctx, r.name, tags); err != nil {
		return azureServer{}, azureTagError("tags.merge", err)
	}
	maps.Copy(tags, s.Tags)
	return r.verifyMergedTags(ctx, s, tags)
}

// ARM can report a successful merge before the server GET reflects it.
// Updating can expose either exact tag set. Only Ready can release the clone.
func (r *azRestore) verifyMergedTags(ctx context.Context, before azureServer,
	want map[string]string) (azureServer, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for attempt := range 16 {
		if attempt > 0 {
			if err := auroraPollPause(ctx, min(r.api.poll, 2*time.Second)); err != nil {
				return azureServer{}, fmt.Errorf("wait for Azure receipt tags: %w", err)
			}
		}
		s, err := r.api.GetServer(ctx, r.name)
		if err != nil {
			return azureServer{}, azureTagError("servers.get", err)
		}
		if !r.freshRestore(s) || !s.SystemData.CreatedAt.Equal(before.SystemData.CreatedAt) {
			return azureServer{}, errors.New("restore identity changed during tag verification")
		}
		matched := maps.Equal(s.Tags, want)
		if !matched && !maps.Equal(s.Tags, before.Tags) {
			return azureServer{}, errors.New("conflicting tags on the restored server")
		}
		switch s.Props.State {
		case "Ready":
			if matched {
				return s, nil
			}
		case "Updating":
			continue
		default:
			return azureServer{}, errors.New("unexpected restore state during tag verification")
		}
	}
	return azureServer{}, errors.New("receipt tags did not appear on the restored server")
}

// ARM can echo arbitrary tag values or credential diagnostics. Keep the
// classification for backoff and RBAC, without forwarding the remote text.
func azureTagError(op string, err error) error {
	var status *ProviderStatusError
	if errors.As(err, &status) {
		if errors.Is(err, ErrAzurePermission) {
			return fmt.Errorf("%w: %w: requires %s", ErrAzurePermission, status,
				azurePermissions[op])
		}
		if errors.Is(err, ErrAzureNotFound) {
			return fmt.Errorf("%w: %w", ErrAzureNotFound, status)
		}
		return status
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, ErrCloneUnavailable} {
		if errors.Is(err, cause) {
			return fmt.Errorf("azure %s: %w", op, cause)
		}
	}
	return fmt.Errorf("azure %s: cannot verify receipt tags, check the ARM activity log", op)
}

// GetServer already checked the subscription, resource group, server ID and
// name. The time window exists only after our conditional PUT's own successful
// operation. A name, FQDN or matching source tags alone never establish ownership.
func (r *azRestore) freshRestore(s azureServer) bool {
	at := s.SystemData.CreatedAt
	source, suffix, ok := strings.Cut(r.src.server.Props.FQDN, ".")
	return !r.started.IsZero() && !at.IsZero() &&
		!at.Before(r.started) && !at.After(r.completed) &&
		strings.EqualFold(s.Location, r.src.server.Location) &&
		ok && strings.EqualFold(source, r.src.server.Name) && !blank(suffix) &&
		sameHost(s.Props.FQDN, r.name+"."+suffix) && !sameHost(s.Props.FQDN, r.src.host)
}

// ARM's tag endpoint merges metadata only. Never resubmit the server PUT,
// change networking or replace inherited tags.
func (a *azureHTTP) mergeTags(ctx context.Context, name string, tags map[string]string) error {
	target := a.base + a.serverPath(name) +
		"/providers/Microsoft.Resources/tags/default?api-version=2021-04-01"
	body := map[string]any{"operation": "Merge", "properties": map[string]any{"tags": tags}}
	_, err := a.do(ctx, "tags.merge", http.MethodPatch, target, nil, body, nil)
	return err
}
