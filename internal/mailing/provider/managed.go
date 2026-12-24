package provider

import (
	"context"
	"net/mail"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/manyforge/manyforge/internal/platform/db"
	"github.com/manyforge/manyforge/internal/platform/notify"
)

// ManagedSES uses the instance role. Profile inputs cannot override its
// credentials, region, configuration set, or feedback destination.
type ManagedSES struct {
	DB                                 *db.DB
	Client                             SESAPI
	Identity                           STSAPI
	Region, ConfigurationSet, TopicARN string
	AccountRate, BusinessRate          int
	Disabled                           bool
}

// ErrManagedRateLimit means no message reached AWS. The campaign worker
// can release the claim without consuming a provider retry.
var ErrManagedRateLimit = &HTTPError{StatusCode: 429}

type managedDelivery struct {
	owner   *ManagedSES
	profile Profile
}

func (m *ManagedSES) transport(from string) SES {
	transport := SES{Client: m.Client, Identity: m.Identity, ConfigurationSet: m.ConfigurationSet,
		FromEmail: from, ExpectedTopicARN: m.TopicARN}
	if arn := strings.SplitN(m.TopicARN, ":", 6); len(arn) == 6 {
		transport.ExpectedAccountID = arn[4]
	}
	return transport
}

func (d *managedDelivery) Verify(ctx context.Context) error {
	m := d.owner
	if m.Disabled {
		return notify.ErrNotAccepted
	}
	var ready bool
	err := m.DB.WithTx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM managed_ses_topic WHERE arn=$1 AND confirmed)", m.TopicARN).Scan(&ready)
	})
	if err != nil || !ready {
		return ErrSESFeedback
	}
	transport := m.transport(d.profile.FromEmail)
	return transport.Verify(ctx)
}

func (d *managedDelivery) Send(ctx context.Context, msg notify.Mail) (SendResult, error) {
	return d.owner.deliver(ctx, msg, &d.profile.ID)
}

func (m *ManagedSES) Send(ctx context.Context, msg notify.Mail) error {
	_, err := m.SendWithID(ctx, msg)
	return err
}

func (m *ManagedSES) SendWithID(ctx context.Context, msg notify.Mail) (string, error) {
	if msg.SupportBusinessID == uuid.Nil || msg.SupportDomainID == uuid.Nil {
		return "", notify.ErrNotAccepted
	}
	result, err := m.deliver(ctx, msg, nil)
	return result.ProviderID, err
}

func (m *ManagedSES) deliver(ctx context.Context, msg notify.Mail, profile *uuid.UUID) (SendResult, error) {
	if m.Disabled {
		return SendResult{}, notify.ErrNotAccepted
	}
	from, err := mail.ParseAddress(msg.From)
	if err != nil {
		return SendResult{}, ErrSenderAddress
	}
	to, err := mail.ParseAddress(msg.To)
	if err != nil {
		return SendResult{}, notify.ErrNotAccepted
	}
	suppressed, err := (notify.DBSuppression{DB: m.DB}).IsSuppressed(ctx, to.Address)
	if err != nil {
		return SendResult{}, notify.ErrNotAccepted
	}
	if suppressed {
		return SendResult{}, notify.ErrSuppressed
	}
	var outcome string
	err = m.DB.WithTx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT managed_ses_authorize($1,$2,$3,$4,$5,$6,$7,$8,$9)", profile, msg.SupportBusinessID, msg.SupportDomainID, from.Address, m.Region, m.TopicARN, m.ConfigurationSet, m.AccountRate, m.BusinessRate).Scan(&outcome)
	})
	if err != nil {
		return SendResult{}, &HTTPError{StatusCode: 503}
	}
	switch outcome {
	case "throttled":
		return SendResult{}, ErrManagedRateLimit
	case "allowed":
	default:
		return SendResult{}, notify.ErrNotAccepted
	}
	transport := m.transport(from.Address)
	tag := "support"
	if profile != nil {
		tag = profile.String()
	}
	transport.Tags = []types.MessageTag{{Name: aws.String("mf_route"), Value: aws.String(tag)}}
	return transport.Send(ctx, msg)
}
