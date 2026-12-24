//go:build integration

package ticketing

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/manyforge/manyforge/internal/platform/errs"
	"github.com/manyforge/manyforge/internal/platform/notify"
)

type managedPortalSender struct{ portalTestMailer }

func (m *managedPortalSender) Send(ctx context.Context, mail notify.Mail) error {
	return m.SendSupportReply(ctx, mail.SupportDomainID, mail)
}

func TestPortalManagedSESSendAs(t *testing.T) {
	ctx, tdb := startReadDB(t)
	rt := seedReadTenant(ctx, t, tdb)
	identity := newIdentityService(tdb, newStubResolver())
	apex, addr := seedSendAsFixture(ctx, t, tdb, rt, "verified")
	override := "help@" + apex
	portalTestSQL(t, ctx, tdb, "UPDATE email_domain SET support_provider='managed_ses',ses_ready_at=now(),ses_region='us-east-1' WHERE business_id=$1", rt.master)
	if _, err := identity.SetInboundAddressSendAs(ctx, rt.owner, rt.master, addr, &override); !errors.Is(err, errs.ErrValidation) {
		t.Fatalf("Resend verification authorized managed identity: %v", err)
	}
	portalTestSQL(t, ctx, tdb, "DELETE FROM mailing_sending_profile WHERE business_id=$1", rt.master)
	senderDomain := seedEmailDomainInTenant(ctx, t, tdb, rt.master, rt.tenantRootID, apex, "provider_route", true)
	portalTestSQL(t, ctx, tdb, "UPDATE email_domain SET ses_ready_at=now(),ses_region='us-east-1' WHERE id=$1", senderDomain)
	if _, err := identity.SetInboundAddressSendAs(ctx, rt.owner, rt.master, addr, &override); err != nil {
		t.Fatal(err)
	}
	m := &managedPortalSender{}
	svc := &PortalService{DB: tdb.App, Resolve: portalTestResolver, ManagedSender: m}
	scope, _ := portalTestScope(t, ctx, svc, rt, "tph:"+uuid.NewString())
	portalTestVerify(t, ctx, svc, scope, &m.portalTestMailer, "customer@example.org")
	mail := m.mails[0]
	if mail.From != override || mail.ReplyTo != "support@support."+apex || mail.SupportBusinessID != rt.master || mail.SupportDomainID == uuid.Nil {
		t.Fatal("unexpected verification sender")
	}
	portalTestSQL(t, ctx, tdb, "UPDATE email_domain SET ses_ready_at=NULL WHERE id=$1", senderDomain)
	other, _ := portalTestScope(t, ctx, svc, rt, "tph:"+uuid.NewString())
	if err := svc.SendContactVerification(ctx, other, "other@example.org"); !errors.Is(err, ErrPortalUnavailable) || len(m.mails) != 1 {
		t.Fatalf("stale override allowed: %v", err)
	}
}
