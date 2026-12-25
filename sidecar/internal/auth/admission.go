package auth

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
)

func listsConfigured(c *config.OAuthConfig) bool {
	return len(c.AllowedEmails)+len(c.AllowedDomains)+len(c.AllowedOrgs) > 0
}

func memberOf(list []string, value string) bool {
	for _, v := range list {
		if value != "" && strings.EqualFold(value, v) {
			return true
		}
	}
	return false
}

func admitted(c *config.OAuthConfig, id Identity) bool {
	if !id.EmailVerified {
		return false
	}
	if memberOf(c.AllowedEmails, id.Email) {
		return true
	}
	issuer, _ := url.Parse(id.Issuer)
	if c.Provider == "github" || id.Issuer == githubIssuer {
		for _, org := range id.Orgs {
			if memberOf(c.AllowedOrgs, org) {
				return true
			}
		}
		return false
	}
	if c.Provider == "google" || (issuer != nil && strings.EqualFold(
		strings.TrimSuffix(issuer.Hostname(), "."), "accounts.google.com")) {
		return memberOf(c.AllowedDomains, id.HostedDomain)
	}
	name, domain, ok := strings.Cut(id.Email, "@")
	return ok && name != "" && memberOf(c.AllowedDomains, domain)
}

func (p *OAuthProvider) trustIssuerEmail() bool {
	if p.cfg == nil || !p.cfg.TrustIssuerEmail {
		return false
	}
	switch p.cfg.Provider {
	case "oidc", "entra", "okta":
		issuer := p.issuer()
		u, err := url.Parse(issuer)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || publicIssuer(issuer) {
			return false
		}
		if strings.EqualFold(u.Hostname(), "login.microsoftonline.com") {
			tenant, _, _ := strings.Cut(strings.TrimLeft(u.Path, "/"), "/")
			if tenant == "" || strings.EqualFold(tenant, "v2.0") {
				return false
			}
		}
		return true
	}
	return false
}

func (p *OAuthProvider) activeOrgs(ctx context.Context, token string) []string {
	if p.cfg == nil || len(p.cfg.AllowedOrgs) == 0 || RoleMappingConfigured(p.cfg) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, org := range p.cfg.AllowedOrgs {
		var membership struct {
			State string `json:"state"`
		}
		endpoint := "https://api.github.com/user/memberships/orgs/" + url.PathEscape(org)
		err := p.getJSON(ctx, endpoint, token, "GitHub membership", &membership)
		if err != nil {
			p.log().Warn("GitHub organization membership unavailable", "organization", org, "error", err)
			if ctx.Err() != nil {
				break
			}
			continue
		}
		if membership.State == "active" {
			return []string{org}
		}
	}
	return nil
}
