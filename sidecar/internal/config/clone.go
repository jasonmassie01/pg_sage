package config

// Clone returns a copy of cfg with slice fields detached from the
// original. It is intended for immutable baseline snapshots used by
// hot-reload/reset code.
func Clone(cfg *Config) *Config {
	if cfg == nil {
		return nil
	}
	cp := *cfg
	cloneDatabases(&cp, cfg)
	cp.Analyzer.DisabledRules = append([]string(nil), cfg.Analyzer.DisabledRules...)
	cp.skippedGroups = copySkippedGroups(cfg.skippedGroups)
	cp.oldSettings = append([]KeyNote(nil), cfg.oldSettings...)
	cp.Verify.IOCapacity = cloneIOCapacity(cfg.Verify.IOCapacity)
	cp.CloudTelemetry.Enabled = cloneBool(cfg.CloudTelemetry.Enabled)
	cp.LakebaseObservability.Streams = append([]string(nil), cfg.LakebaseObservability.Streams...)
	cp.LakebaseObservability.Bindings = append([]LakebaseObservabilityBinding(nil),
		cfg.LakebaseObservability.Bindings...)
	cp.API.TrustedProxies = append([]string(nil), cfg.API.TrustedProxies...)
	cp.API.TrustedOrigins = append([]string(nil), cfg.API.TrustedOrigins...)
	cp.API.AccessLog = cloneBool(cfg.API.AccessLog)
	cp.OAuth.AllowedEmails = append([]string(nil), cfg.OAuth.AllowedEmails...)
	cp.OAuth.AllowedDomains = append([]string(nil), cfg.OAuth.AllowedDomains...)
	cp.OAuth.AllowedOrgs = append([]string(nil), cfg.OAuth.AllowedOrgs...)
	cp.OAuth.RoleMapping = append([]OAuthRoleMapping(nil), cfg.OAuth.RoleMapping...)
	cp.OAuth.DatabaseGrantMapping = append([]OAuthDatabaseGrant(nil),
		cfg.OAuth.DatabaseGrantMapping...)
	cp.Briefing.Channels = append(
		[]string(nil), cfg.Briefing.Channels...)
	cloneAlerting(&cp.Alerting, cfg.Alerting)
	cp.Analyzer.LockChain.SafePatterns = append(
		[]string(nil), cfg.Analyzer.LockChain.SafePatterns...)
	cp.Runaway.Policies = append(
		[]RunawayPolicy(nil), cfg.Runaway.Policies...)
	cp.Runaway.SafePatterns = append(
		[]string(nil), cfg.Runaway.SafePatterns...)
	cp.LogWatch.Enabled = cloneBool(cfg.LogWatch.Enabled)
	cp.LogWatch.ExcludeApplications = append(
		[]string(nil), cfg.LogWatch.ExcludeApplications...)
	cp.SchemaLint.IncludeSchemas = append(
		[]string(nil), cfg.SchemaLint.IncludeSchemas...)
	cp.SchemaLint.ExcludeSchemas = append(
		[]string(nil), cfg.SchemaLint.ExcludeSchemas...)
	cp.SchemaLint.DisabledRules = append(
		[]string(nil), cfg.SchemaLint.DisabledRules...)
	cloneSRESignals(&cp.SRE, cfg.SRE)
	cloneAuditAndOAuth(&cp, cfg) // audit.go
	return &cp
}

// cloneAlerting deep-copies the alerting block's routes, webhooks and
// repeat intervals into dst.
func cloneAlerting(dst *AlertingConfig, src AlertingConfig) {
	dst.Routes = append([]AlertRoute(nil), src.Routes...)
	for i := range dst.Routes {
		dst.Routes[i].Channels = append([]string(nil), src.Routes[i].Channels...)
	}
	dst.RepeatMinutes = cloneIntMap(src.RepeatMinutes)
	dst.Webhooks = append([]WebhookConfig(nil), src.Webhooks...)
	for i := range dst.Webhooks {
		if src.Webhooks[i].Headers == nil {
			continue
		}
		dst.Webhooks[i].Headers = make(map[string]string, len(src.Webhooks[i].Headers))
		for k, v := range src.Webhooks[i].Headers {
			dst.Webhooks[i].Headers[k] = v
		}
	}
}

func cloneBool(value *bool) *bool {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneDatabases(cp, cfg *Config) {
	cp.Databases = append([]DatabaseConfig(nil), cfg.Databases...)
	for i := range cp.Databases {
		cp.Databases[i].Tags = append(
			[]string(nil), cfg.Databases[i].Tags...)
		cp.Databases[i].ExecutorEnabled = cloneBool(cfg.Databases[i].ExecutorEnabled)
		cp.Databases[i].LLMEnabled = cloneBool(cfg.Databases[i].LLMEnabled)
		cp.Databases[i].Verify.IOCapacity = cloneIOCapacity(
			cfg.Databases[i].Verify.IOCapacity)
		cp.Databases[i].Replicas = append([]DatabaseReplica(nil),
			cfg.Databases[i].Replicas...)
	}

}
