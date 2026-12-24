//go:build integration

package inbox

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestManagedSESReceiptRoutingAndReplay(t *testing.T) {
	ctx, tdb, svc := startResendDB(t)
	first := seedResendTenant(ctx, t, tdb, true)
	second := seedResendTenant(ctx, t, tdb, true)
	resend := seedResendTenant(ctx, t, tdb, true)
	system := seedIngestTenant(ctx, t, tdb)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tdb.Super.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE email_domain SET ses_receiving_at=now(), ses_ready_at=now(), ses_region='us-east-1'
		WHERE business_id IN ($1,$2)`, first.business, second.business)
	// Account for clock differences between the test host and database.
	var now time.Time
	if err := tdb.Super.QueryRow(ctx, "SELECT clock_timestamp()+interval '1 second'").Scan(&now); err != nil {
		t.Fatal(err)
	}
	receipt := SESReceipt{
		Recipients: []string{resend.address, system.address, "nobody@" + first.domain},
		Sender:     "ada@customer.test", ReceivedAt: now,
		Auth: AuthResults{SPF: "fail", DKIM: "pass"},
	}
	unexpected := func() ([]byte, error) {
		t.Fatal("S3 read for unroutable recipient")
		return nil, nil
	}
	if err := svc.ReceiveSES(ctx, receipt, unexpected); err != nil {
		t.Fatal(err)
	}
	stale := receipt
	stale.Recipients = []string{first.address}
	stale.ReceivedAt = now.Add(-time.Hour)
	if err := svc.ReceiveSES(ctx, stale, unexpected); err != nil {
		t.Fatal(err)
	}
	receipt.Recipients = []string{first.address, "SUPPORT@" + first.domain}
	temporary := errors.New("S3 unavailable")
	if err := svc.ReceiveSES(ctx, receipt, func() ([]byte, error) { return nil, temporary }); !errors.Is(err, temporary) {
		t.Fatalf("download failure = %v", err)
	}
	// The sender controls all MIME headers. Only signed metadata authorizes
	// delivery to the first business and supplies the authentication results.
	raw := append([]byte("Authentication-Results: amazonses.com; spf=pass; dkim=fail; dmarc=pass\r\n"),
		pngAttachmentMessage(second.address, receipt.Sender, "Help", "original@example.org", replayPNG)...)
	deliver := func(r SESReceipt, body []byte) {
		t.Helper()
		loads := 0
		if err := svc.ReceiveSES(ctx, r, func() ([]byte, error) {
			loads++
			return body, nil
		}); err != nil || loads != 1 {
			t.Fatalf("ReceiveSES downloads = %d, error = %v", loads, err)
		}
	}
	deliver(receipt, raw)
	deliver(receipt, raw)
	// An overlapping Resend route can deliver the same RFC Message-ID.
	if err := svc.ReceiveResend(ctx, first.business, "overlap", []string{first.address}, raw); err != nil {
		t.Fatal(err)
	}
	if ticketCount(ctx, t, tdb, first.business) != 1 || ticketCount(ctx, t, tdb, second.business) != 0 {
		t.Fatal("message replay or MIME header created extra tickets")
	}
	if countSuper(ctx, t, tdb.Super, "SELECT count(*) FROM attachment WHERE business_id=$1", first.business) != 1 {
		t.Fatal("expected exactly one attachment after replay")
	}
	if countSuper(ctx, t, tdb.Super, `SELECT count(*) FROM ticket_message WHERE business_id=$1 AND
		auth_results = '{"spf":"fail","dkim":"pass","dmarc":""}'::jsonb`, first.business) != 1 {
		t.Fatal("signed SES verdicts missing")
	}

	// SES rewrites the outbound Message-ID. The envelope token and the
	// regional wire Message-ID must each work independently.
	var id uuid.UUID
	var token string
	if err := tdb.Super.QueryRow(ctx, "SELECT id, reply_token FROM ticket WHERE business_id=$1", first.business).Scan(&id, &token); err != nil {
		t.Fatal(err)
	}
	receipt.Recipients = []string{first.address, "support+" + token + "@" + first.domain}
	deliver(receipt, rfc822(receipt.Sender, second.address, "Reply", "reply@example.org", "", "token only"))
	account, agent := uuid.New(), uuid.New()
	exec(`INSERT INTO account(id,email,display_name,status,created_at,updated_at)
		VALUES ($1,'agent@example.org','Agent','active',now(),now())`, account)
	exec(`INSERT INTO principal(id,kind,account_id,created_at) VALUES ($1,'human',$2,now())`, agent, account)
	exec(`INSERT INTO ticket_message (ticket_id,business_id,tenant_root_id,direction,author_principal_id,message_id,ses_message_id,body_text,delivery_state)
		VALUES ($1,$2,$2,'outbound',$3,'local@example.org','ses-id','response','sent')`, id, first.business, agent)
	receipt.Recipients = []string{first.address, second.address}
	deliver(receipt, rfc822(receipt.Sender, first.address, "Reply", "second@example.org", "ses-id@us-east-1.amazonses.com", "headers only"))
	if ticketCount(ctx, t, tdb, first.business) != 1 || ticketCount(ctx, t, tdb, second.business) != 1 ||
		countSuper(ctx, t, tdb.Super, "SELECT count(*) FROM ticket_message WHERE ticket_id=$1", id) != 4 {
		t.Fatal("SES threading or business isolation failed")
	}

	// Disable receiving between the first lookup and the ingestion transaction.
	receipt.Recipients = []string{first.address}
	err := svc.ReceiveSES(ctx, receipt, func() ([]byte, error) {
		exec("UPDATE email_domain SET ses_receiving_at=NULL WHERE business_id=$1", first.business)
		return rfc822(receipt.Sender, first.address, "New", "late@example.org", "", "late"), nil
	})
	if err != nil || ticketCount(ctx, t, tdb, first.business) != 1 {
		t.Fatalf("lost route was not dropped: %v", err)
	}
}
