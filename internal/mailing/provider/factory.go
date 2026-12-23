package provider

import (
	"context"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/google/uuid"

	"github.com/manyforge/manyforge/internal/platform/db"
	"github.com/manyforge/manyforge/internal/platform/notify"
)

// Factory owns the shared dependencies used to construct provider clients.
type Factory struct {
	ManagedSES          *ManagedSES
	Disabled            bool // rejects all modes before constructing a provider client
	DB                  *db.DB
	DKIMSealer          KeyOpener
	RelaySender         notify.Sender
	HTTPClient          *http.Client
	ResendBaseURL       string
	SESEndpointResolver sesv2.EndpointResolverV2
}

// Build rejects disabled mail, otherwise constructs the client selected by profile.Mode.
func (f *Factory) Build(ctx context.Context, profile Profile) (Deliverer, error) {
	if f.Disabled {
		return nil, notify.ErrNotAccepted
	}
	switch profile.Mode {
	case "relay":
		if profile.EmailDomainID == nil {
			return nil, ErrSenderDomain
		}
		return &Relay{DB: f.DB, Sealer: f.DKIMSealer, Sender: f.RelaySender, EmailDomainID: *profile.EmailDomainID}, nil
	case "resend":
		return &Resend{APIKey: profile.ResendAPIKey, FromEmail: profile.FromEmail, BaseURL: f.ResendBaseURL, Client: f.HTTPClient}, nil
	case "ses":
		if profile.ManagedSES {
			if f.ManagedSES == nil || profile.ID == uuid.Nil ||
				profile.SESRegion != f.ManagedSES.Region ||
				profile.SESConfigurationSet != f.ManagedSES.ConfigurationSet ||
				(profile.SNSTopicARN != "" && profile.SNSTopicARN != f.ManagedSES.TopicARN) {
				return nil, ErrSESConfiguration
			}
			return &managedDelivery{owner: f.ManagedSES, profile: profile}, nil
		}
		return NewSES(ctx, profile, f.SESEndpointResolver, f.HTTPClient)
	default:
		return nil, ErrProviderConfiguration
	}
}
