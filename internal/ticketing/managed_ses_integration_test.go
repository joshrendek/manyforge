//go:build integration

package ticketing

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"
	"github.com/manyforge/manyforge/internal/platform/errs"
)

type domainSESStub struct {
	creates  int
	verified bool
}

func (f *domainSESStub) CreateEmailIdentity(context.Context, *sesv2.CreateEmailIdentityInput, ...func(*sesv2.Options)) (*sesv2.CreateEmailIdentityOutput, error) {
	f.creates++
	if f.creates > 1 {
		return nil, &types.AlreadyExistsException{}
	}
	return &sesv2.CreateEmailIdentityOutput{}, nil
}
func (f *domainSESStub) GetEmailIdentity(context.Context, *sesv2.GetEmailIdentityInput, ...func(*sesv2.Options)) (*sesv2.GetEmailIdentityOutput, error) {
	attrs := &types.DkimAttributes{Tokens: []string{"one", "two", "three"}, SigningHostedZone: aws.String("dkim.amazonses.com"), SigningEnabled: true, Status: types.DkimStatusPending}
	if f.verified {
		attrs.Status = types.DkimStatusSuccess
	}
	return &sesv2.GetEmailIdentityOutput{DkimAttributes: attrs, VerifiedForSendingStatus: f.verified}, nil
}
func TestManagedSESDomainLifecycle(t *testing.T) {
	ctx, tdb := startReadDB(t)
	rt := seedReadTenant(ctx, t, tdb)
	resolver := newStubResolver()
	svc := newIdentityService(tdb, resolver)
	fake := &domainSESStub{}
	svc.SES, svc.SESRegion = fake, "us-east-1"
	domain := uniqueDomain("managed")
	d, err := svc.CreateEmailDomain(ctx, rt.owner, rt.master, CreateEmailDomainInput{Domain: domain, Mode: "provider_route"})
	if err != nil {
		t.Fatal(err)
	}
	change := func(action string) (EmailDomain, error) {
		return svc.ConfigureSES(ctx, rt.owner, rt.master, d.ID, action)
	}
	if _, err = change("provision"); !errors.Is(err, errs.ErrConflict) || fake.creates != 0 {
		t.Fatalf("unverified: %v", err)
	}
	resolver.records["_manyforge."+domain] = []string{d.DNSChallenge.VerificationTXT.Value}
	if _, err = svc.VerifyEmailDomain(ctx, rt.owner, rt.master, d.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		pending, err := change("provision")
		if err != nil {
			t.Fatal(err)
		}
		m := pending.ManagedSES
		if m == nil || m.Status != "pending" || len(m.Records) != 4 || m.Records[0].Value != "one.dkim.amazonses.com" || m.Records[3].Name != domain || m.Receiving || pending.SupportProvider != "legacy" {
			t.Fatalf("pending: %+v", m)
		}
	}
	if _, err = change("enable_receiving"); err == nil {
		t.Fatal("accepted pending identity")
	}
	fake.verified = true
	for _, action := range []string{"refresh", "enable_receiving", "use_managed", "disable_receiving", "use_legacy"} {
		updated, err := change(action)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		wantReceive := action == "enable_receiving" || action == "use_managed"
		wantManaged := action == "use_managed" || action == "disable_receiving"
		if updated.ManagedSES.Status != "verified" || updated.ManagedSES.Receiving != wantReceive || (updated.SupportProvider == "managed_ses") != wantManaged {
			t.Fatalf("%s: %+v", action, updated)
		}
	}
	delete(resolver.records, "_manyforge."+domain)
	if _, err = change("provision"); err == nil || fake.creates != 2 {
		t.Fatal("missing DNS proof allowed provisioning")
	}
	if _, err = change("enable_receiving"); err == nil {
		t.Fatal("lost ownership left SES active")
	}
}
