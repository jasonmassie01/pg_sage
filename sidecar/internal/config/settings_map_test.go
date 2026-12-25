package config

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestAllSettingsMapped(t *testing.T) {
	classes, err := parseKeyClasses(keyClassesData)
	if err != nil {
		t.Fatal(err)
	}
	for key, class := range classes {
		row, ok := settingMap()[key]
		if !ok || row.class != class {
			t.Errorf("Decide what this setting is: add it to settings_map.txt: %s", key)
		}
	}
	var walk func(reflect.Type, string)
	walk = func(typ reflect.Type, prefix string) {
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct {
			return
		}
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
			if !f.IsExported() || name == "" || name == "-" {
				continue
			}
			key := prefix + name
			ft := f.Type
			if ft.Kind() == reflect.Struct {
				walk(ft, key+".")
				continue
			}
			if ft.Kind() == reflect.Slice && ft.Elem().Kind() == reflect.Struct {
				walk(ft.Elem(), key+"[].")
				continue
			}
			if _, ok := settingMap()[key]; !ok {
				t.Errorf("Decide what this setting is: add it to settings_map.txt: %s", key)
			}
		}
	}
	walk(reflect.TypeOf(Config{}), "")
}

func TestNextConfigRetainsProtectionAndNeverDisplaysCredentials(t *testing.T) {
	const raw = `postgres:
  password: example-private-value
clone:
  neon:
    ttl_minutes: 120
  max_clone_age_minutes: 60
advisor:
  enabled: false
trust:
  tier3_high_risk: true
forecaster:
  min_r_squared: 0.7
`
	cleaned, notes, err := NextConfig(raw)
	if err != nil || !strings.Contains(cleaned, "example-private-value") ||
		strings.Contains(fmt.Sprint(notes), "example-private-value") || strings.Contains(cleaned, "tier3_high_risk") {
		t.Fatal("unsafe cleanup", err)
	}
	if !strings.Contains(fmt.Sprint(notes), "Yours differs") || len(notes) < 4 {
		t.Fatalf("%v", notes)
	}
	var cfg Config
	if err := yaml.Unmarshal([]byte(cleaned), &cfg); err != nil || cfg.Clone.MaxCloneAgeMinutes != 60 ||
		!slices.Contains(cfg.Analyzer.DisabledRules, "advisor:*") {
		t.Fatal(cfg.Analyzer.DisabledRules, err)
	}
	for _, v := range []string{"not yaml: [", "unknown_section: true", "a: 1\n---\na: 2"} {
		if _, _, err := NextConfig(v); err == nil {
			t.Errorf("accepted invalid input %q", v)
		}
	}
}

func TestNextConfigConcurrentIdempotent(t *testing.T) {
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			clean, _, err := NextConfig("clone: {neon: {ttl_minutes: 45}}")
			if err != nil || !strings.Contains(clean, "max_clone_age_minutes: 45") {
				t.Errorf("merged %s %v", clean, err)
			}
			again, _, err := NextConfig(clean)
			if err != nil || again != clean {
				t.Errorf("rewrite changed after a second application %v", err)
			}
		}()
	}
	wg.Wait()
}

func TestSettingsRejectDuplicateBeforeRetirementOrMerge(t *testing.T) {
	for _, raw := range []string{
		"trust: {tier3_high_risk: true, tier3_high_risk: false}",
		"advisor: {enabled: true, enabled: false}",
		"advisor: {enabled: true}\nadvisor: {enabled: false}",
		"analyzer: {disabled_rules: [advisor:*]}\nadvisor: {enabled: invalid}",
	} {
		if _, _, err := NextConfig(raw); err == nil {
			t.Errorf("migration accepted %q", raw)
		}
		if _, _, err := translateSettings(raw); err == nil {
			t.Errorf("startup accepted %q", raw)
		}
	}
}

func TestOldAPIKeyWarningIsNotAuthentication(t *testing.T) {
	cfg := newDefaults()
	cfg.APIKey = "private-example-value"
	cfg.warnOldSettings()
	notes := fmt.Sprint(cfg.OldSettings())
	if !strings.Contains(notes, "SAGE_API_KEY") || !strings.Contains(notes, "token") ||
		strings.Contains(notes, cfg.APIKey) {
		t.Fatal("missing safe legacy API setting notice")
	}
}
