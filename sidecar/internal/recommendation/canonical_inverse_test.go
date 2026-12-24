package recommendation

import "testing"

// CHG-05: two spellings of the undo of an index drop compare equal, and
// nothing else does. No database or concurrency tests: pure functions.
func TestCanonicalInverse(t *testing.T) {
	const drop = `DROP INDEX CONCURRENTLY "public"."st_a";`
	const canonical = "CREATE INDEX CONCURRENTLY st_a ON public.orders USING btree (status)"
	cases := []struct{ name, forward, inverse, want string }{
		{"as the rules store it", drop,
			"CREATE INDEX st_a ON public.orders USING btree (status);", canonical},
		{"as the executor queues it", drop, canonical, canonical},
		{"spaces around the semicolon", drop, " " + canonical + " ; \n", canonical},
		{"unique", drop, "CREATE UNIQUE INDEX u ON public.orders USING btree (code);",
			"CREATE UNIQUE INDEX CONCURRENTLY u ON public.orders USING btree (code)"},
		{"inner text keeps its bytes", drop,
			"CREATE INDEX st_a ON public.orders USING btree (status) WHERE (code = 'a;  B');",
			"CREATE INDEX CONCURRENTLY st_a ON public.orders USING btree (status) " +
				"WHERE (code = 'a;  B')"},
		{"no undo", drop, "", ""},
		{"keyword in the name", drop,
			"CREATE INDEX concurrently_1 ON public.orders (status);",
			"CREATE INDEX CONCURRENTLY concurrently_1 ON public.orders (status)"},
		{"malformed forward", "DROP INDEXED s;", "CREATE INDEX x ON t(i);",
			"CREATE INDEX x ON t(i);"},
		{"more than one statement", drop + " SELECT 1;", "CREATE INDEX x ON t(i);",
			"CREATE INDEX x ON t(i);"},
		{"not a restore", drop, "DROP INDEX public.st_a;", "DROP INDEX public.st_a;"},
		{"undo of a build", "CREATE INDEX CONCURRENTLY a ON public.t (x);",
			"DROP INDEX public.a;", "DROP INDEX public.a;"},
		{"undo of a setting", "ALTER SYSTEM SET work_mem = '8MB';",
			"ALTER SYSTEM RESET work_mem;", "ALTER SYSTEM RESET work_mem;"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := CanonicalInverse(c.forward, c.inverse)
			if got != c.want {
				t.Fatalf("CanonicalInverse = %q, want %q", got, c.want)
			}
			if again := CanonicalInverse(c.forward, got); again != got {
				t.Fatalf("not idempotent: %q", again)
			}
		})
	}
	if CanonicalInverse(drop, canonical) ==
		CanonicalInverse(drop, "CREATE INDEX st_b ON public.orders USING btree (status);") {
		t.Fatal("the undo of another index compares equal")
	}
}
