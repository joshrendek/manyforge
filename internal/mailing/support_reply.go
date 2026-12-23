package mailing

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/manyforge/manyforge/internal/platform/notify"
)

// ErrSupportProfileUnavailable means the business's support profile cannot
// send right now: missing, not verified, unsupported, or its credential could not
// be opened. The caller retries and finally marks the reply failed (spec 017 R13).
var ErrSupportProfileUnavailable = errors.New("mailing: support sending profile unavailable")

// SendSupportReply sends one support-desk reply through the given business-owned
// Resend or SES profile (spec 017 R10). It never falls back to another transport (R11).
// mailing_profile_context only returns verified profiles. The provider cache is
// keyed by the profile's updated_at, so a rotated credential is used on the next
// call. Returned errors never contain provider response bodies.
func (s *Service) SendSupportReply(ctx context.Context, profileID uuid.UUID, m notify.Mail) error {
	_, err := s.SendSupportReplyWithID(ctx, profileID, "", "", m)
	return err
}

// SendSupportReplyWithID returns the SES response ID for header threading.
// Managed campaigns cannot lend their shared credentials to a profile send.
func (s *Service) SendSupportReplyWithID(ctx context.Context, profileID uuid.UUID, expectedProvider, inbound string, m notify.Mail) (string, error) {
	if s.Providers == nil {
		return "", ErrSupportProfileUnavailable
	}
	profile, err := s.resolveSystemProfile(ctx, profileID, false)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrSupportProfileUnavailable, err)
	}
	if profile.provider.ManagedSES || (profile.provider.Mode != "resend" && profile.provider.Mode != "ses") {
		return "", ErrSupportProfileUnavailable
	}
	// The portal releases its reservation locks before provider I/O. Reject a
	// changed provider or an override no longer covered by the profile.
	if expectedProvider != "" {
		if profile.provider.Mode != expectedProvider {
			return "", ErrSupportProfileUnavailable
		}
		if !strings.EqualFold(m.From, inbound) {
			_, fromDomain, hasFrom := strings.Cut(m.From, "@")
			_, profileDomain, hasProfile := strings.Cut(profile.provider.FromEmail, "@")
			if !hasFrom || !hasProfile || !strings.EqualFold(fromDomain, profileDomain) {
				return "", ErrSupportProfileUnavailable
			}
		}
	}
	deliverer, err := s.Providers.Resolve(ctx, profile.provider)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrSupportProfileUnavailable, err)
	}
	result, err := deliverer.Send(ctx, m)
	if err != nil {
		return "", fmt.Errorf("mailing: support reply send: %w", err)
	}
	if profile.provider.Mode == "ses" {
		return result.ProviderID, nil
	}
	return "", nil
}
