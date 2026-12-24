package main

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/manyforge/manyforge/internal/inbox"
	"github.com/manyforge/manyforge/internal/mailing"
	"github.com/manyforge/manyforge/internal/mailing/provider"
	"github.com/manyforge/manyforge/internal/platform/config"
	"github.com/manyforge/manyforge/internal/platform/ratelimit"
	"github.com/manyforge/manyforge/internal/ticketing"
)

func wireManagedSES(ctx context.Context, cfg config.Config, svc *mailing.Service, webhooks *mailing.WebhookHandler, identity *ticketing.IdentityService, inbound *inbox.Service, logger *slog.Logger) error {
	m := cfg.ManagedSES
	if m.Region == "" {
		return nil
	}
	opts := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(m.Region), awsconfig.WithHTTPClient(&http.Client{Timeout: 30 * time.Second})}
	if m.AccessKeyID != "" {
		opts = append(opts, awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(m.AccessKeyID, m.SecretAccessKey, "")))
	}
	clientConfig, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return err
	}
	// Let the outbox decide retries for non-idempotent SendEmail calls.
	client := sesv2.NewFromConfig(clientConfig, func(o *sesv2.Options) { o.Retryer = aws.NopRetryer{} })
	identity.SES, identity.SESRegion = client, m.Region
	svc.ManagedSES = &provider.ManagedSES{
		DB: svc.DB, Client: client, Identity: sts.NewFromConfig(clientConfig),
		Region: m.Region, TopicARN: m.FeedbackTopic, ConfigurationSet: m.ConfigurationSet,
		AccountRate: m.AccountRate, BusinessRate: m.BusinessRate, Disabled: cfg.OutboundMailDisabled,
	}
	webhooks.ManagedTopic = m.FeedbackTopic
	webhooks.ManagedInbound = &mailing.ManagedInboundHandler{
		SNS: webhooks.SNS, S3: s3.NewFromConfig(clientConfig), Inbound: inbound,
		TopicARN: m.ReceiptTopic, Bucket: m.Bucket, Prefix: m.Prefix,
		MaxReceivedBytes: cfg.InboundMaxBytes, Logger: logger,
		DomainLimiter: ratelimit.NewTokenBucket(cfg.MailingWebhookProfileRateRPS, cfg.MailingWebhookProfileRateBurst),
	}
	return nil
}
