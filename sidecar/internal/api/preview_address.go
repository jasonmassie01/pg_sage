package api

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/egress"
	"github.com/pg-sage/sidecar/internal/reach"
)

// Admin-managed PostgreSQL is commonly on a private network. Resolve once
// and pin the dial while keeping the configured hostname for TLS and OAuth.
func previewAddress(ctx context.Context, host string) (string, bool) {
	user := UserFromContext(ctx)
	if user == nil || user.ID <= 0 || user.Role != "admin" {
		ip, status := resolveSafeHost(host)
		return ip, status == hostAllowed
	}
	ip, err := registrationAddress(ctx, host)
	return ip, err == nil
}

func registrationAddress(ctx context.Context, host string) (string, error) {
	switch strings.ToLower(strings.TrimSuffix(host, ".")) {
	case "", "metadata", "metadata.google.internal":
		return "", egress.ErrBlocked
	}
	if strings.ContainsAny(host, "/%@,") {
		return "", egress.ErrBlocked
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return "", err
	}
	if len(addresses) == 0 {
		return "", egress.ErrBlocked
	}
	for _, addr := range addresses {
		if err := egress.CheckAddr(addr); err != nil {
			return "", err
		}
	}
	return addresses[0].Unmap().String(), nil
}

func validPinnedAddress(ctx context.Context, ip string) bool {
	addr, err := netip.ParseAddr(ip)
	if err != nil || egress.CheckAddr(addr) != nil {
		return false
	}
	if user := UserFromContext(ctx); user != nil && user.ID > 0 && user.Role == "admin" {
		return true
	}
	_, allowed := previewAddress(ctx, ip)
	return allowed
}

type previewError struct{ result *ConnectionTestResult }

func (e previewError) Error() string { return e.result.Text }

func connectionFailure(r reach.Reason) *ConnectionTestResult {
	return &ConnectionTestResult{Status: "error", Error: r.Text, Reason: r.Code, Text: r.Text, Todo: r.Todo,
		Details: r.Details}
}

// PreviewRegistration uses only the typed credentials and the administrator's
// existing authority. No DDL or durable write belongs to this step.
func PreviewRegistration(ctx context.Context, observation, action string) error {
	target, err := url.Parse(observation)
	if err != nil || target.Hostname() == "" {
		return ErrDatabaseConnection
	}
	ip, err := registrationAddress(ctx, target.Hostname())
	if err != nil {
		if errors.Is(err, egress.ErrBlocked) {
			return previewError{connectionFailure(
				reach.Reason{Code: "address_blocked", Text: "This address is blocked.",
					Todo: "Use the address of your PostgreSQL server."})}
		}
		return previewError{connectionFailure(reach.Explain(err, reach.Endpoint{}))}
	}
	for i, dsn := range []string{observation, action} {
		if dsn == "" {
			continue
		}
		result := testDatabaseRole(ctx, dsn, ip, i == 0)
		if !result.OK {
			return previewError{result}
		}
	}
	return nil
}
