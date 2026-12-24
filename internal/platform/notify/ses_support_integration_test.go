//go:build integration

package notify

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type captureManagedSES struct{ captureSender }

func (s *captureManagedSES) SendWithID(ctx context.Context, m Mail) (string, error) {
	return "ses-rewritten-42", s.Send(ctx, m)
}

func TestSupportSESDelivery(t *testing.T) {
	ctx, tdb := startSendDB(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tdb.Super.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("managed without profile and with regional message ID", func(t *testing.T) {
		st := seedSendTenant(ctx, t, tdb, "pending")
		custom, _ := seedResendIdentity(ctx, t, tdb, st, "verified")
		exec("DELETE FROM mailing_sending_profile WHERE business_id=$1", st.master)
		exec("UPDATE email_domain SET support_provider='managed_ses',ses_ready_at=now(),ses_region='us-east-1' WHERE business_id=$1", st.master)
		managed, shared := &captureManagedSES{}, &captureSender{}
		sub := SendSubscriber{Sender: shared, ManagedSender: managed}
		if err := handleWith(ctx, t, tdb, sub, repliedEvent(t, st)); err != nil {
			t.Fatal(err)
		}
		if shared.calls != 0 || managed.calls != 1 || managed.last.From != custom || managed.last.ReplyTo != verpAddress(custom, st.replyToken) ||
			managed.last.SupportBusinessID != st.master || managed.last.SupportDomainID == uuid.Nil || managed.last.InReplyTo != "parent-1@example.com" {
			t.Fatalf("unexpected delivery shared=%d managed=%d", shared.calls, managed.calls)
		}
		assertRefs := func(business uuid.UUID, ref string, want string) {
			t.Helper()
			var aliases []string
			err := tdb.App.WithTx(ctx, func(tx pgx.Tx) error {
				return tx.QueryRow(ctx, "SELECT support_ses_thread_refs($1,$2,$3)", business, st.master, []string{ref}).Scan(&aliases)
			})
			if err != nil || strings.Join(aliases, ",") != want {
				t.Fatalf("thread aliases=%v err=%v", aliases, err)
			}
		}
		assertRefs(st.master, "ses-rewritten-42@us-east-1.amazonses.com", st.rfcMessageID)
		assertRefs(st.master, "ses-rewritten-42@amazonses.com.example.com", "")
		assertRefs(uuid.New(), "ses-rewritten-42@email.amazonses.com", "")
	})

	t.Run("explicit BYO SES", func(t *testing.T) {
		st := seedSendTenant(ctx, t, tdb, "pending")
		custom, pid := seedResendIdentity(ctx, t, tdb, st, "verified")
		exec("UPDATE email_domain SET support_provider='ses' WHERE business_id=$1", st.master)
		exec("UPDATE mailing_sending_profile SET mode='ses', ses_region='us-east-1',ses_configuration_set='events',sns_topic_arn='arn:aws:sns:us-east-1:123456789012:events' WHERE id=$1", pid)
		managed, shared, profile := &captureManagedSES{}, &captureSender{}, &captureProfileSender{}
		sub := SendSubscriber{Sender: shared, ManagedSender: managed, ProfileSender: profile}
		if err := handleWith(ctx, t, tdb, sub, repliedEvent(t, st)); err != nil {
			t.Fatal(err)
		}
		if shared.calls != 0 || managed.calls != 0 || profile.calls != 1 || profile.profileID != pid || profile.last.From != custom || profile.last.ReplyTo != verpAddress(custom, st.replyToken) {
			t.Fatal("BYO SES misrouted")
		}
	})

	for _, test := range []struct{ name, sql string }{
		{"lost SES verification", "UPDATE email_domain SET ses_ready_at=NULL WHERE business_id=$1"},
		{"lost ownership", "UPDATE email_domain SET verified_at=NULL WHERE business_id=$1"},
		{"stale send as", "UPDATE inbound_address SET send_as='help@foreign.example.org' WHERE kind='custom' AND business_id=$1"},
		{"BYO SES with Resend profile", "UPDATE email_domain SET support_provider='ses' WHERE business_id=$1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			st := seedSendTenant(ctx, t, tdb, "pending")
			seedResendIdentity(ctx, t, tdb, st, "verified")
			exec("UPDATE email_domain SET support_provider='managed_ses',ses_ready_at=now(),ses_region='us-east-1' WHERE business_id=$1", st.master)
			exec(test.sql, st.master)
			managed, shared, profile := &captureManagedSES{}, &captureSender{}, &captureProfileSender{}
			sub := SendSubscriber{Sender: shared, ManagedSender: managed, ProfileSender: profile}
			ev := repliedEvent(t, st)
			ev.Attempts, ev.MaxAttempts = 2, 3
			if err := handleWith(ctx, t, tdb, sub, ev); err != nil {
				t.Fatal(err)
			}
			if shared.calls+managed.calls+profile.calls != 0 || deliveryState(ctx, t, tdb, st.messageRowID) != "failed" {
				t.Fatal("invalid route did not fail closed")
			}
		})
	}
}
