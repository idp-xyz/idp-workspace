package integration

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"idp-workspace/adapters/store/postgres"
)

// ADR-0001 D123: a migration below the newest one that ran, and that has not run, is refused by name, and nothing is run: not the one that
// is pending either.
func TestMigrateRefusesADatabaseWithoutAnEarlierMigrationAndRunsNothing(t *testing.T) {
	ctx := context.Background()
	ownerURL, _ := scratchDB(t)
	conn, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	exec := func(q string) {
		t.Helper()
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	state := func() (s string) {
		t.Helper()
		if err := conn.QueryRow(ctx, `SELECT string_agg(concat_ws(' ', version, name, applied_at), ', ' ORDER BY version) FROM schema_migrations`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	for _, forget := range []string{`version = 6`, `version = (SELECT max(version) FROM schema_migrations)`} {
		exec(`DELETE FROM schema_migrations WHERE ` + forget)
		before := state()
		applied, err := postgres.Migrate(ctx, ownerURL)
		if err == nil || !strings.Contains(err.Error(), "0006_run_sources.sql") || len(applied) != 0 {
			t.Fatalf("without %s: applied %v, %v", forget, applied, err)
		}
		if after := state(); after != before {
			t.Fatalf("without %s the refusal changed the database:\n%s\n%s", forget, before, after)
		}
	}
}
