package migrations_test

import (
	"context"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"

	"github.com/levonn-dev/vgkeep/libs/go/pgtest"
	"github.com/levonn-dev/vgkeep/services/auth/migrations"
)

// newTestDB resets the shared pgtest container to an empty public schema,
// so migration steps always start from a blank slate regardless of prior tests.
func newTestDB(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	url := pgtest.URL(t)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{"DROP SCHEMA public CASCADE", "CREATE SCHEMA public"} {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			_ = conn.Close(ctx)
			t.Fatal(err)
		}
	}
	_ = conn.Close(ctx)
	return url
}

// A key registered before signing_keys.alg existed is labelled EdDSA by migration 000005,
// and later inserts must name their algorithm.
func TestSigningKeyAlgBackfill(t *testing.T) {
	url := newTestDB(t)
	src, err := iofs.New(migrations.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	m, err := migrate.NewWithSourceInstance("iofs", src, strings.Replace(url, "postgres://", "pgx5://", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = m.Close() }()
	if err := m.Migrate(4); err != nil {
		t.Fatalf("migrate to 4: %v", err)
	}

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, `INSERT INTO signing_keys (kid, public_key) VALUES ('old-kid', 'b2xk')`); err != nil {
		t.Fatal(err)
	}

	if err := m.Migrate(5); err != nil {
		t.Fatalf("migrate to 5: %v", err)
	}
	var alg string
	if err := conn.QueryRow(ctx, `SELECT alg FROM signing_keys WHERE kid = 'old-kid'`).Scan(&alg); err != nil {
		t.Fatal(err)
	}
	if alg != "EdDSA" {
		t.Fatalf("pre-existing key alg = %q, want EdDSA", alg)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO signing_keys (kid, public_key) VALUES ('no-alg', 'eA')`); err == nil {
		t.Fatal("insert without alg must fail: the column has no default")
	}
}
