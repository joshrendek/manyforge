//go:build integration

package mailing_test

import (
	"context"
	"os"
	"testing"

	"github.com/manyforge/manyforge/internal/platform/db/testdb"
)

func TestManagedSESMigrationRoundTrip(t *testing.T) {
	ctx := context.Background()
	db, err := testdb.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	seed := seedMailingTenant(ctx, t, db)
	svc, _ := campaignService(t, ctx, db, seed)
	seedSupportAddress(ctx, t, db, seed.businessID)
	for _, name := range []string{"0163_support_sender.down", "0162_managed_ses.down", "0162_managed_ses.up", "0163_support_sender.up"} {
		sql, err := os.ReadFile("../../migrations/" + name + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Super.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	p, err := svc.GetSendingProfile(ctx, seed.principalID, seed.businessID)
	if err != nil || p.ManagedSES || p.Mode != "resend" || p.Status != "verified" || !p.HasCredentials {
		t.Fatalf("existing Resend profile changed: %v", err)
	}
	var sender, from string
	if err = db.Super.QueryRow(ctx, "SELECT provider,from_address FROM get_support_identity($1,$1)", seed.businessID).Scan(&sender, &from); err != nil || sender != "resend" || from != "support@support.example.test" {
		t.Fatalf("support identity after migrations: %s %s %v", sender, from, err)
	}
}
