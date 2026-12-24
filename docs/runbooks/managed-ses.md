# Managed Amazon SES

ManyForge can use a single AWS account for multiple businesses. Each business proves control of its own domains.
The instance manages AWS credentials. Each business selects its receiving domains, support sender, and campaign provider separately.
The shared system sender still uses `outboundMail.provider`.

A blank `managedSES.region` disables managed SES. Database upgrades leave existing Resend routes in place.
The application creates SES identities only when an inbox administrator selects Connect domain.
It never edits DNS, receipt rules, or AWS permissions.

## Instance configuration

Use a commercial AWS region that supports [SES receiving](https://docs.aws.amazon.com/ses/latest/dg/receiving-email-mx-record.html).
Request production sending access in that region before customer delivery.

Set the following Helm values or the corresponding environment variables.
The environment variable prefix is `MANYFORGE_MANAGED_SES_`.

| Helm value | Variable suffix | Purpose |
| --- | --- | --- |
| `managedSES.region` | `REGION` | Region for SES, SNS, and S3 |
| `managedSES.configurationSet` | `CONFIGURATION_SET` | SES configuration set for delivery events |
| `managedSES.feedbackTopic` | `FEEDBACK_TOPIC` | SNS topic ARN for outbound events |
| `managedSES.receiptTopic` | `RECEIPT_TOPIC` | Separate SNS topic ARN for received email |
| `managedSES.bucket` | `BUCKET` | Private S3 bucket for raw messages |
| `managedSES.prefix` | `PREFIX` | Exact S3 key prefix with trailing slash, for example `receipts/` |
| `managedSES.accountRPS` | `ACCOUNT_RPS` | Managed sends per second across replicas, default 10 |
| `managedSES.businessRPS` | `BUSINESS_RPS` | Managed sends per second per business, default 5 |

Set both limits within the account quota. Reserve capacity for other applications and system mail.
The server requires the existing mailing and DKIM master keys, public URL, and production reply token key.
Keep the same reply token key through the migration. Configure attachment storage separately with `blob.url`.

The AWS SDK uses its default credential chain. This includes any AWS credentials that the deployment mounts for blob storage.
For separate credentials, set `managedSES.secretName` to a Kubernetes Secret with keys `access-key-id` and `secret-access-key`.
Direct deployments can use the variable suffixes `ACCESS_KEY_ID` and `SECRET_ACCESS_KEY` together.

Grant the application role these permissions for the configured resources.

- `ses:CreateEmailIdentity` and `ses:GetEmailIdentity` for domain onboarding.
- `ses:SendEmail` for authorized identities.
- `ses:GetAccount`, `ses:GetConfigurationSet`, `ses:GetConfigurationSetEventDestinations`, and access to `sts:GetCallerIdentity` for campaign setup.
- `s3:GetObject` for the receipt prefix only.

## AWS routing

1. Create two standard SNS topics in the same account and region.
2. Restrict publishing to the intended SES account and resources.
3. Send Bounce, Complaint, and Delivery events from the configuration set to the feedback topic.
4. Configure an [SES receipt rule](https://docs.aws.amazon.com/ses/latest/dg/receiving-email-action-s3.html) for the support subdomains.
5. Enable spam and virus scanning.
6. Use the S3 action with the configured bucket, prefix, and receipt topic.
7. Enable bucket encryption and block public access.
8. Leave message encryption off in the SES action. The application reads raw email directly.
9. Set an S3 expiration policy that allows time for retries.
10. Deploy ManyForge with the instance configuration.
11. Subscribe each topic to its HTTPS endpoint on the public ManyForge origin.
12. Leave raw SNS delivery disabled for both subscriptions.

| SNS topic | Endpoint |
| --- | --- |
| Receipts | `/api/v1/inbound/managed-ses/receipt` |
| Feedback | `/api/v1/inbound/managed-ses/feedback` |

ManyForge authenticates the SNS signature and topic before it accepts a subscription or event.
Managed sends require a confirmed feedback subscription.
If the subscription ends, ManyForge blocks managed sends until a new confirmation arrives.

Incoming mail uses the recipients from the signed SES receipt.
ManyForge ignores unknown addresses and messages that predate the route.
The application skips virus detections and messages over the configured inbound size limit.
A temporary storage or database failure returns HTTP 503 for retry.

## Pilot one domain

1. In Support, open Inbox settings.
2. Add a support subdomain in `provider_route` mode or select an existing one.
3. Publish the ManyForge ownership TXT record.
4. Select Verify.
5. Select Connect domain.
6. Publish the three [DKIM records from SES](https://docs.aws.amazon.com/ses/latest/APIReference-V2/API_DkimAttributes.html).
7. Select Refresh status.
8. After SES confirms the identity, add the custom support address.
9. For a separate From domain, repeat the ownership and SES steps for that domain.
10. Make sure that the receipt rule covers the support subdomain.
11. Enable receiving in ManyForge.
12. Change only the support subdomain MX record to the displayed value.
13. Send a test message with an attachment from an external mailbox.
14. Select Managed Amazon SES for support replies.
15. If necessary, set Send replies as to an address on the second verified domain.
16. Test replies, repeated deliveries, administrator alerts, and portal contact verification.

Support uses one sender per business. If several domains select SES, the oldest custom address among them determines the sender.
A business can also select its own verified SES profile for replies.
This choice uses the credentials from Mailing. Managed receiving still uses the instance account.

Keep the Resend profile during DNS propagation. Changing the campaign provider can remove the Resend webhook.
ManyForge blocks removal while a verified custom provider route still uses legacy replies or lacks SES receiving.
Wait for old mail and webhook retries to drain before changing the campaign provider.

For campaigns, select Managed Amazon SES in Mailing and use an exact verified From domain.
Save the profile. Run provider verification. Send a test.
Make sure that feedback reaches ManyForge before a large send.

## Rollback

If Resend still has the original profile and webhook, select Default (Resend) for replies.
Restore the previous support MX record. Keep SES receiving active until the DNS change takes effect.
After the last SES deliveries arrive, disable receiving for that domain.
If the profile already changed, restore and test Resend first.
