package ticketing

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/manyforge/manyforge/internal/authz"
	"github.com/manyforge/manyforge/internal/platform/audit"
	"github.com/manyforge/manyforge/internal/platform/db/dbgen"
	"github.com/manyforge/manyforge/internal/platform/errs"
	"github.com/manyforge/manyforge/internal/platform/httpx"
)

// SESIdentityAPI exposes only the operations required for Easy DKIM onboarding.
type SESIdentityAPI interface {
	CreateEmailIdentity(context.Context, *sesv2.CreateEmailIdentityInput, ...func(*sesv2.Options)) (*sesv2.CreateEmailIdentityOutput, error)
	GetEmailIdentity(context.Context, *sesv2.GetEmailIdentityInput, ...func(*sesv2.Options)) (*sesv2.GetEmailIdentityOutput, error)
}

type ManagedSESDomain struct {
	Status    string         `json:"status"`
	Region    string         `json:"region"`
	Receiving bool           `json:"receiving"`
	Records   []SESDNSRecord `json:"records"`
}
type SESDNSRecord struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

func (s *IdentityService) sesDomain(row dbgen.EmailDomain) *ManagedSESDomain {
	if s.SES == nil && row.SesRegion == nil {
		return nil
	}
	d := &ManagedSESDomain{Status: "unconfigured", Region: s.SESRegion, Records: []SESDNSRecord{}, Receiving: row.SesReceivingAt.Valid}
	if row.SesRegion == nil {
		return d
	}
	d.Region = *row.SesRegion
	d.Status = "pending"
	if row.SesReadyAt.Valid && row.VerifiedAt.Valid && d.Region == s.SESRegion && s.SES != nil {
		d.Status = "verified"
	}
	if row.SesDkimZone != nil {
		for _, token := range row.SesDkimTokens {
			d.Records = append(d.Records, SESDNSRecord{"CNAME", token + "._domainkey." + row.Domain, token + "." + *row.SesDkimZone})
		}
	}
	if row.Mode == dbgen.EmailDomainModeProviderRoute {
		d.Records = append(d.Records, SESDNSRecord{"MX", row.Domain, "10 inbound-smtp." + d.Region + ".amazonaws.com"})
	}
	return d
}

func (h *IdentityHandler) configureSES(w http.ResponseWriter, r *http.Request) {
	pid, ok := httpx.PrincipalFromContext(r.Context())
	bid, e1 := pathUUID(r, "id")
	did, e2 := pathUUID(r, "did")
	if !ok || e1 != nil || e2 != nil {
		httpx.WriteError(w, r, errs.ErrNotFound)
		return
	}
	var body struct {
		Action string `json:"action"`
	}
	if !httpx.DecodeJSON(w, r, &body) {
		return
	}
	d, err := h.svc.ConfigureSES(r.Context(), pid, bid, did, body.Action)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, toEmailDomainResp(d))
}

// The caller must prove current DNS ownership before we use the instance role.
// Read after create so a retry can recover an uncommitted AWS success.
func (s *IdentityService) readSESIdentity(ctx context.Context, row dbgen.EmailDomain, create bool) (*types.DkimAttributes, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	records, err := s.Resolver.LookupTXT(ctx, "_manyforge."+row.Domain)
	var dnsErr *net.DNSError
	if err != nil && (!errors.As(err, &dnsErr) || !dnsErr.IsNotFound) {
		return nil, false, errs.ErrUpstream
	}
	if !containsExact(records, row.VerifyToken) {
		return nil, false, errValidation("Publish the ManyForge ownership record before you configure SES.")
	}
	if create {
		_, err = s.SES.CreateEmailIdentity(ctx, &sesv2.CreateEmailIdentityInput{EmailIdentity: aws.String(row.Domain)})
		var exists *types.AlreadyExistsException
		if err != nil && !errors.As(err, &exists) {
			return nil, false, errs.ErrUpstream
		}
	}
	identity, err := s.SES.GetEmailIdentity(ctx, &sesv2.GetEmailIdentityInput{EmailIdentity: aws.String(row.Domain)})
	var missing *types.NotFoundException
	if errors.As(err, &missing) {
		if !create {
			return nil, false, nil
		}
		return nil, false, errs.ErrUpstream
	}
	if err != nil {
		return nil, false, errs.ErrUpstream
	}
	attrs := identity.DkimAttributes
	if attrs == nil || len(attrs.Tokens) != 3 || aws.ToString(attrs.SigningHostedZone) == "" {
		return nil, false, errValidation("This domain needs SES Easy DKIM records.")
	}
	return attrs, identity.VerifiedForSendingStatus && attrs.SigningEnabled && attrs.Status == types.DkimStatusSuccess, nil
}

func (s *IdentityService) ConfigureSES(ctx context.Context, pid, bid, did uuid.UUID, action string) (EmailDomain, error) {
	var row dbgen.EmailDomain
	load := func(tx pgx.Tx) error {
		perms, err := authz.Resolve(ctx, tx, pid, bid)
		if err != nil {
			return err
		}
		if !perms.Has(authz.PermInboxManage) {
			return errs.ErrNotFound
		}
		row, err = dbgen.New(tx).GetEmailDomain(ctx, dbgen.GetEmailDomainParams{ID: did, BusinessID: bid})
		return err
	}
	if err := s.DB.WithPrincipal(ctx, pid, load); err != nil {
		return EmailDomain{}, mapIdentityErr(err)
	}
	if !row.VerifiedAt.Valid && action != "disable_receiving" && action != "use_legacy" {
		return EmailDomain{}, errs.ErrConflict
	}
	if action != "provision" && action != "refresh" && row.Mode != dbgen.EmailDomainModeProviderRoute {
		return EmailDomain{}, errValidation("Select a provider route for support mail.")
	}
	provider := row.SupportProvider
	region, zone, tokens := row.SesRegion, row.SesDkimZone, row.SesDkimTokens
	ready, receiving := row.SesReadyAt.Valid, row.SesReceivingAt.Valid
	var proofErr error
	switch action {
	case "provision", "refresh":
		if s.SES == nil {
			return EmailDomain{}, errValidation("Managed SES is unavailable.")
		}
		attrs, verified, err := s.readSESIdentity(ctx, row, action == "provision")
		if err != nil {
			// An authoritative negative clears both permissions. Transient
			// provider or resolver failures leave the last successful proof intact.
			if !errors.Is(err, errs.ErrValidation) || (!ready && !receiving) {
				return EmailDomain{}, err
			}
			proofErr = err
			ready, receiving = false, false
		} else if attrs == nil {
			// An operator removed the AWS identity. Offer Connect domain again.
			region, zone, tokens, ready, receiving = nil, nil, nil, false, false
		} else {
			if !verified || region == nil || *region != s.SESRegion {
				receiving = false
			}
			region, zone, tokens, ready = &s.SESRegion, attrs.SigningHostedZone, attrs.Tokens, verified
		}
	case "disable_receiving":
		receiving = false
	case "use_legacy":
		provider = "legacy"
	case "use_ses":
		provider = "ses"
	case "use_managed", "enable_receiving":
		if s.SES == nil || !ready || region == nil || *region != s.SESRegion {
			return EmailDomain{}, errValidation("Finish SES domain verification first.")
		}
		if action == "use_managed" {
			provider = "managed_ses"
		} else {
			receiving = true
		}
	default:
		return EmailDomain{}, errValidation("Unknown SES action.")
	}
	previous := row
	err := s.DB.WithPrincipal(ctx, pid, func(tx pgx.Tx) error {
		if err := load(tx); err != nil {
			return err
		}
		if row.TenantRootID != previous.TenantRootID || row.VerifiedAt != previous.VerifiedAt || !row.UpdatedAt.Equal(previous.UpdatedAt) {
			return errs.ErrConflict
		}
		if action == "use_ses" {
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mailing_sending_profile WHERE business_id=$1 AND tenant_root_id=$2 AND mode='ses' AND NOT managed_ses AND status='verified')`, bid, row.TenantRootID).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return errValidation("Set up a verified Amazon SES sending profile for this business first.")
			}
		}
		result, err := tx.Exec(ctx, `UPDATE email_domain SET support_provider=$1,ses_region=$2,ses_dkim_zone=$3,ses_dkim_tokens=$4,
 ses_ready_at=CASE WHEN $5 THEN coalesce(ses_ready_at,now()) END,
 ses_receiving_at=CASE WHEN $6 THEN coalesce(ses_receiving_at,now()) END,updated_at=clock_timestamp()
 WHERE id=$7 AND business_id=$8 AND tenant_root_id=$9 AND updated_at=$10 AND verified_at IS NOT DISTINCT FROM $11`,
			provider, region, zone, tokens, ready, receiving, did, bid, row.TenantRootID, row.UpdatedAt, row.VerifiedAt)
		if err != nil {
			return err
		}
		if result.RowsAffected() != 1 {
			return errs.ErrConflict
		}
		if err := load(tx); err != nil {
			return err
		}
		target := "email_domain"
		return audit.Write(ctx, tx, audit.Entry{
			BusinessID: &bid, TenantRootID: &row.TenantRootID, ActorPrincipalID: &pid,
			Action: "email_domain.ses." + action, TargetType: &target, TargetID: &did,
			NewValue: map[string]any{"provider": provider, "ready": ready, "receiving": receiving},
		})
	})
	if err != nil {
		return EmailDomain{}, mapIdentityErr(err)
	}
	if proofErr != nil {
		return EmailDomain{}, proofErr
	}
	return s.toEmailDomain(row, s.dkimStateForList(row)), nil
}
