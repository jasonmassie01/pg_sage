package config

import (
	"strings"
	"testing"
)

// Every ?database= API accepts only letters, digits, '_', '-' and '.' up
// to 63 characters; a fleet database the dashboard cannot select must be
// refused at load, naming the entry and the rule.
func TestValidateFleetDatabases_NameMustBeSelectable(t *testing.T) {
	fleet := func(name string) *Config {
		return &Config{Mode: "fleet", Databases: []DatabaseConfig{
			{Name: "ok", Host: "h"}, {Name: name, Host: "h"}}}
	}
	for _, name := range []string{"orders prod", "Orders (EU)", "orders/eu", "ordérs",
		"orders;drop", strings.Repeat("a", 64)} {
		err := fleet(name).validateFleetDatabases()
		if err == nil || !strings.Contains(err.Error(), "databases[1]") ||
			!strings.Contains(err.Error(), "letters, digits") {
			t.Errorf("name %q: err = %v, want databases[1] and the allowed characters",
				name, err)
		}
	}
	for _, name := range []string{"orders", "Orders.EU-1_x", strings.Repeat("a", 63)} {
		if err := fleet(name).validateFleetDatabases(); err != nil {
			t.Errorf("name %q: unexpected error %v", name, err)
		}
	}
}

func TestValidateDatabaseName(t *testing.T) {
	if err := ValidateDatabaseName(""); err == nil {
		t.Error("empty name accepted")
	}
	if err := ValidateDatabaseName("a b"); err == nil || !strings.Contains(err.Error(), `"a b"`) {
		t.Errorf("err = %v, want the rejected name quoted", err)
	}
	if err := ValidateDatabaseName("prod-1.eu_x"); err != nil {
		t.Errorf("valid name refused: %v", err)
	}
}
