package notify

import (
	"context"
	"errors"
	"net/mail"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// SupportIdentity is a locked snapshot of a custom route. The provider and
// sender ID stay private so callers cannot substitute a different business.
type SupportIdentity struct {
	senderID       uuid.UUID
	businessID     uuid.UUID
	fromAddress    string
	status         string
	inboundAddress string
	provider       string
}

func (id SupportIdentity) From() string    { return id.fromAddress }
func (id SupportIdentity) Inbound() string { return id.inboundAddress }

// LookupSupportIdentity returns found=true even for a blocked route. Callers
// must never replace such a route with the system sender.
func LookupSupportIdentity(ctx context.Context, tx pgx.Tx, businessID, tenantRootID uuid.UUID) (SupportIdentity, bool, error) {
	id := SupportIdentity{businessID: businessID}
	err := tx.QueryRow(ctx,
		"SELECT sender_id, from_address, sender_status, inbound_address, provider FROM get_support_identity($1, $2)",
		businessID, tenantRootID).Scan(&id.senderID, &id.fromAddress, &id.status, &id.inboundAddress, &id.provider)
	if errors.Is(err, pgx.ErrNoRows) {
		return SupportIdentity{}, false, nil
	}
	if err != nil {
		return SupportIdentity{}, false, err
	}
	for _, address := range []string{id.fromAddress, id.inboundAddress} {
		parsed, err := mail.ParseAddress(address)
		if err != nil || parsed.Address != address {
			id.status = "unverified"
		}
	}
	return id, true, nil
}

func (id SupportIdentity) Available(profile SupportProfileSender, managed Sender) bool {
	if id.status != "verified" {
		return false
	}
	switch id.provider {
	case "managed_ses":
		return managed != nil
	case "resend", "ses":
		return profile != nil
	default:
		return false
	}
}

// Send returns the SES response ID for correlating replies. Other transports
// return an empty ID. The locked identity always determines the From address.
func (id SupportIdentity) Send(ctx context.Context, profile SupportProfileSender, managed Sender, m Mail) (string, error) {
	if !id.Available(profile, managed) {
		return "", ErrNotAccepted
	}
	m.From, m.EnvelopeFrom, m.DKIM = id.fromAddress, id.fromAddress, nil
	if id.provider == "managed_ses" {
		m.SupportBusinessID, m.SupportDomainID = id.businessID, id.senderID
		if sender, ok := managed.(interface {
			SendWithID(context.Context, Mail) (string, error)
		}); ok {
			return sender.SendWithID(ctx, m)
		}
		return "", managed.Send(ctx, m)
	}
	if sender, ok := profile.(interface {
		SendSupportReplyWithID(context.Context, uuid.UUID, string, string, Mail) (string, error)
	}); ok {
		return sender.SendSupportReplyWithID(ctx, id.senderID, id.provider, id.inboundAddress, m)
	}
	return "", profile.SendSupportReply(ctx, id.senderID, m)
}
