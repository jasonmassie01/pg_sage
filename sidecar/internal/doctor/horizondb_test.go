package doctor

import "testing"

// Classification is pure. Exercise the actual database and role set separately.
func TestHorizonDBIdentity(t *testing.T) {
	host := "sample.rw.x.centralus.horizondb.azure.com"
	tests := []struct {
		host  string
		roles []string
		want  string
	}{
		{host, nil, "horizondb"},
		{host, []string{"azure_pg_admin"}, "horizondb"},
		{"pool.sample.ro.x.centralus.horizondb.azure.com.", nil, "horizondb"},
		{host + ".invalid", nil, "unknown"},
		{"", nil, "unknown"},
		{"sample.postgres.database.azure.com", []string{"azure_pg_admin"}, "azure"},
	}
	for _, tc := range tests {
		got := DetectProvider(ProviderFacts{Host: tc.host, Roles: tc.roles})
		if got.Provider != tc.want || (tc.want == "horizondb" &&
			(got.Code != "AZ" || got.Name != "Azure HorizonDB")) {
			t.Errorf("%q: got %+v, want %q", tc.host, got, tc.want)
		}
	}
}
