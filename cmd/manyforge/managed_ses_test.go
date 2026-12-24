package main

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/manyforge/manyforge/internal/inbox"
	"github.com/manyforge/manyforge/internal/mailing"
	"github.com/manyforge/manyforge/internal/mailing/provider"
	"github.com/manyforge/manyforge/internal/platform/config"
	"github.com/manyforge/manyforge/internal/ticketing"
)

func TestWireManagedSES(t *testing.T) {
	ctx := context.Background()
	svc := &mailing.Service{}
	webhooks := mailing.NewWebhookHandler(nil, nil, nil)
	identity := &ticketing.IdentityService{}
	inbound := &inbox.Service{}
	cfg := config.Config{}
	wire := func() {
		t.Helper()
		if err := wireManagedSES(ctx, cfg, svc, webhooks, identity, inbound, nil); err != nil {
			t.Fatal(err)
		}
	}
	wire()
	if svc.ManagedSES != nil || identity.SES != nil || webhooks.ManagedInbound != nil || webhooks.ManagedTopic != "" {
		t.Fatal("disabled managed SES changed the mail services")
	}
	factory := &provider.Factory{ManagedSES: svc.ManagedSES}
	if _, err := factory.Build(ctx, provider.Profile{Mode: "resend"}); err != nil {
		t.Fatal(err)
	}
	if _, err := factory.Build(ctx, provider.Profile{Mode: "ses", ManagedSES: true, ID: uuid.New()}); !errors.Is(err, provider.ErrSESConfiguration) {
		t.Fatalf("managed profile without an instance: %v", err)
	}

	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", t.TempDir()+"/missing")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", t.TempDir()+"/missing")
	cfg.ManagedSES = config.ManagedSES{
		Region: "us-east-1", ConfigurationSet: "managed", FeedbackTopic: "feedback", ReceiptTopic: "receipts",
		Bucket: "mailbox-test", Prefix: "incoming/", AccountRate: 10, BusinessRate: 5,
		AccessKeyID: "test", SecretAccessKey: "test",
	}
	cfg.OutboundMailDisabled = true
	cfg.MailingWebhookProfileRateRPS = 1
	cfg.MailingWebhookProfileRateBurst = 1
	wire()
	m := svc.ManagedSES
	if m == nil || m.Client == nil || m.Identity == nil || !m.Disabled || m.TopicARN != "feedback" || webhooks.ManagedTopic != m.TopicARN {
		t.Fatal("managed sender or feedback handler is misconfigured")
	}
	if identity.SES == nil || identity.SESRegion != m.Region {
		t.Fatal("managed domain service is misconfigured")
	}
	h := webhooks.ManagedInbound
	if h == nil || h.SNS != webhooks.SNS || h.Inbound != inbound || h.S3 == nil || h.TopicARN != "receipts" || h.Bucket != "mailbox-test" || h.Prefix != "incoming/" || h.DomainLimiter == nil {
		t.Fatal("managed receipt handler is misconfigured")
	}
}
