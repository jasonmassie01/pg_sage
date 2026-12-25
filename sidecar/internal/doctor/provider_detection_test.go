package doctor

import "testing"

// The runtime probe suite checks errors, cancellation and actual PostgreSQL.
// Here a name is translated for a person without network or shared state.
func TestDoctorRuntimePlatforms(t *testing.T) {
	for _, name := range []string{"self-managed", "azure", "horizondb", "neon", "supabase", "azure-cosmos",
		"rds", "aurora", "alloydb", "cloud-sql", "lakebase"} {
		p := runtimePlatform(name)
		if p.Name == "" || p.Provider != name || providerCheck(p).Status != StatusPass {
			t.Errorf("runtime %q gave %#v", name, p)
		}
	}
	for _, name := range []string{"", "unknown", "on-site"} {
		p := runtimePlatform(name)
		if p != unknownPlatform || providerCheck(p).Status != StatusUnknown {
			t.Errorf("%q: %+v", name, p)
		}
	}
}
