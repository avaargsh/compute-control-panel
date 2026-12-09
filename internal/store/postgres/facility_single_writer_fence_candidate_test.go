package postgres

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func applyFacilityCutoverCandidate(ctx context.Context, db *sql.DB) error {
	ddl, err := os.ReadFile("../../../migrations/candidates/facility_single_writer_fence.sql")
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, string(ddl)); err != nil {
		return err
	}
	return tx.Commit()
}

func facilityCutoverError(err error, code, message string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code && pgErr.Message == message
}

func checkFacilityCutoverFrozenTables(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	var relations []string
	for _, table := range []string{"facility_budgets", "reservations", "charges", "joint_evidence", "power_charges", "release_preflights"} {
		rel := "ccp_thermal_shadow_candidate." + table
		relations = append(relations, rel)
		for _, query := range []string{
			"INSERT INTO " + rel + " SELECT * FROM " + rel + " WHERE false",
			"UPDATE " + rel + " SET facility_id=facility_id WHERE false",
			"DELETE FROM " + rel + " WHERE false",
		} {
			if _, err := db.ExecContext(ctx, query); !facilityCutoverError(err, "55000", "facility shadow candidate is frozen") {
				t.Fatalf("shadow mutation not fenced: %s: %v", query, err)
			}
		}
	}
	// Include the complete FK-connected group so a foreign-key error
	// cannot mask the cutover trigger's intended denial.
	if _, err := db.ExecContext(ctx, "TRUNCATE "+strings.Join(relations, ",")); !facilityCutoverError(err, "55000", "facility shadow candidate is frozen") {
		t.Fatalf("shadow group truncate not fenced: %v", err)
	}
}
