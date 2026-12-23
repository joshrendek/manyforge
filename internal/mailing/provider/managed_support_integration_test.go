//go:build integration

package provider

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/manyforge/manyforge/internal/platform/db/testdb"
	"github.com/manyforge/manyforge/internal/platform/notify"
)

type supportSESClient struct {
	SESAPI
	calls int
	last  *sesv2.SendEmailInput
}

func (s *supportSESClient) SendEmail(_ context.Context, input *sesv2.SendEmailInput, _ ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error) {
	s.calls++
	s.last = input
	return &sesv2.SendEmailOutput{MessageId: aws.String("ses-support-result")}, nil
}

func TestManagedSESSupportAuthorization(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	tdb, err := testdb.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tdb.Close(context.Background())
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tdb.Super.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	biz, domain := uuid.New(), uuid.New()
	const topic = "arn:aws:sns:us-east-1:123456789012:feedback"
	const from = "help@support.example.com"
	exec("INSERT INTO business(id,tenant_root_id,name,status) VALUES($1,$1,'Support','active')", biz)
	exec("INSERT INTO business_closure(ancestor_id,descendant_id,depth,tenant_root_id) VALUES($1,$1,0,$1)", biz)
	exec(`INSERT INTO email_domain(id,business_id,tenant_root_id,domain,mode,verify_token,verified_at,support_provider,ses_ready_at,ses_region)
      VALUES($1,$2,$2,'support.example.com','provider_route','fixture',now(),'managed_ses',now(),'us-east-1')`, domain, biz)
	exec("INSERT INTO inbound_address(business_id,tenant_root_id,address,kind,email_domain_id) VALUES($1,$1,$2,'custom',$3)", biz, from, domain)
	client := &supportSESClient{}
	sender := &ManagedSES{DB: tdb.App, Client: client, Region: "us-east-1", ConfigurationSet: "managed", TopicARN: topic, BusinessRate: 5, AccountRate: 10}
	msg := notify.Mail{From: from, To: "receiver@example.org", Subject: "Reply", BodyText: "Test", MessageID: "local@support.example.com", ReplyTo: "help+MixedCase@support.example.com", SupportBusinessID: biz, SupportDomainID: domain}
	denied := func(reason string, m notify.Mail, want error) {
		t.Helper()
		calls := client.calls
		if err := sender.Send(ctx, m); !errors.Is(err, want) || client.calls != calls {
			t.Fatalf("%s: err=%v before=%d after=%d", reason, err, calls, client.calls)
		}
	}
	denied("unconfirmed topic", msg, notify.ErrNotAccepted)
	exec("INSERT INTO managed_ses_topic(arn,confirmed,changed_at) VALUES($1,true,now())", topic)
	err = tdb.App.WithTx(ctx, func(tx pgx.Tx) error {
		route, found, err := notify.LookupSupportIdentity(ctx, tx, biz, biz)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("missing support route")
		}
		source := msg
		source.From, source.SupportBusinessID, source.SupportDomainID = "forged@example.org", uuid.Nil, uuid.Nil
		id, err := route.Send(ctx, nil, sender, source)
		if err == nil && id != "ses-support-result" {
			return errors.New("missing SES result ID")
		}
		return err
	})
	if err != nil {
		t.Fatalf("authorized send: %v", err)
	}
	if client.calls != 1 || aws.ToString(client.last.ConfigurationSetName) != "managed" || len(client.last.EmailTags) != 1 ||
		aws.ToString(client.last.EmailTags[0].Name) != "mf_route" || aws.ToString(client.last.EmailTags[0].Value) != "support" {
		t.Fatal("wrong SES feedback configuration")
	}
	raw := string(client.last.Content.Raw.Data)
	if !strings.Contains(raw, "From: "+from+"\r\n") || !strings.Contains(raw, "Reply-To: "+msg.ReplyTo+"\r\n") || strings.Contains(raw, biz.String()) || strings.Contains(raw, domain.String()) {
		t.Fatal("incorrect SES headers or internal IDs in MIME")
	}

	bad := msg
	bad.SupportBusinessID = uuid.New()
	denied("foreign business", bad, notify.ErrNotAccepted)
	bad = msg
	bad.SupportDomainID = uuid.New()
	denied("foreign route", bad, notify.ErrNotAccepted)
	bad = msg
	bad.From = "wrong@support.example.com"
	denied("wrong local part", bad, notify.ErrNotAccepted)
	exec("INSERT INTO email_suppression(email,reason) VALUES($1,'hard_bounce')", msg.To)
	denied("suppressed", msg, notify.ErrSuppressed)
	exec("DELETE FROM email_suppression WHERE email=$1", msg.To)

	for _, scope := range []string{"account", "business:" + biz.String()} {
		// Keep the window closed across second boundaries without sleeps.
		exec("UPDATE managed_ses_budget SET window_start=now()+interval '1 minute',used=100 WHERE scope=$1", scope)
		calls := client.calls
		err := sender.Send(ctx, msg)
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.StatusCode != 429 || client.calls != calls {
			t.Fatalf("%s throttle err=%v", scope, err)
		}
		exec("UPDATE managed_ses_budget SET window_start=now()-interval '1 minute' WHERE scope=$1", scope)
	}
	exec("UPDATE email_domain SET ses_ready_at=NULL WHERE id=$1", domain)
	denied("revoked SES identity", msg, notify.ErrNotAccepted)
	exec("UPDATE email_domain SET ses_ready_at=now(),verified_at=NULL WHERE id=$1", domain)
	denied("lost domain ownership", msg, notify.ErrNotAccepted)
}
