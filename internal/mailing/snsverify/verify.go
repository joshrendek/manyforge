// Package snsverify verifies Amazon SNS HTTP messages before mailing webhook
// handlers trust their contents. SNS URLs and Amazon Trust issuer URLs have separate
// allowlists. Both use the repository's SSRF-screened HTTP client.
package snsverify

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha1" // #nosec G505 -- SNS SignatureVersion 1 requires SHA-1 compatibility.
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/manyforge/manyforge/internal/platform/netsafe"
)

const (
	maxCertificateBytes             = 64 << 10
	certificateCacheTTL             = 24 * time.Hour
	certificateFailureTTL           = time.Minute
	certificateFetchWindow          = time.Minute
	maxCertificateKeys              = 32
	maxCertificateFailures          = 64
	maxCertificateFetches           = 8
	maxConcurrentCertificateFetches = 8
	maxConcurrentFetchesPerTopic    = 1
	maxTopicFetchStates             = 64
	topicStateIdleTTL               = certificateFailureTTL
)

// ErrTopicStateCapacity indicates that every bounded topic state is active.
var ErrTopicStateCapacity = errors.New("sns: topic state capacity exhausted")

var (
	snsHostPattern  = regexp.MustCompile(`^sns\.[a-z0-9-]+\.amazonaws\.com(\.cn)?$`)
	certPathPattern = regexp.MustCompile(`^/SimpleNotificationService-[A-Za-z0-9_-]{1,128}\.pem$`)
)

// Message is the signed outer SNS envelope. Message contains the provider
// payload as an exact JSON string and is decoded only after this envelope passes.
type Message struct {
	Type             string  `json:"Type"`
	MessageID        string  `json:"MessageId"`
	TopicARN         string  `json:"TopicArn"`
	Subject          *string `json:"Subject,omitempty"`
	Message          string  `json:"Message"`
	Timestamp        string  `json:"Timestamp"`
	Token            string  `json:"Token,omitempty"`
	SubscribeURL     string  `json:"SubscribeURL,omitempty"`
	SignatureVersion string  `json:"SignatureVersion"`
	Signature        string  `json:"Signature"`
	SigningCertURL   string  `json:"SigningCertURL"`
}

type httpDoer interface {
	Do(*http.Request) (*http.Response, error)
}

type cachedKey struct {
	key       *rsa.PublicKey
	expiresAt time.Time
}

type topicFetchState struct {
	failures    map[string]time.Time
	fetchWindow time.Time
	fetches     int
	inFlight    int
	lastUsed    time.Time
}

// Verifier validates SNS envelopes and confirms signed subscriptions. Client,
// Roots, and Now are injectable for deterministic tests.
type Verifier struct {
	Client httpDoer
	Roots  *x509.CertPool
	Now    func() time.Time

	mu         sync.Mutex
	cache      map[string]cachedKey
	topics     map[string]*topicFetchState
	fetchSlots chan struct{}
}

// New returns a verifier using a guarded outbound client.
func New() *Verifier {
	client := netsafe.NewClient(10 * time.Second)
	client.CheckRedirect = func(req *http.Request, _ []*http.Request) error {
		return validateSNSURL(req.URL.String(), false)
	}
	return &Verifier{
		Client: client, Now: time.Now,
		cache: make(map[string]cachedKey), topics: make(map[string]*topicFetchState),
		fetchSlots: make(chan struct{}, maxConcurrentCertificateFetches),
	}
}

// Verify parses raw as an SNS envelope, binds it to the configured topic before
// certificate retrieval, and verifies its RSA signature.
func (v *Verifier) Verify(ctx context.Context, raw []byte, expectedTopicARN string) (Message, error) {
	var msg Message
	if err := json.Unmarshal(raw, &msg); err != nil {
		return Message{}, errors.New("sns: invalid envelope")
	}
	if expectedTopicARN == "" || msg.TopicARN != expectedTopicARN {
		return Message{}, errors.New("sns: topic mismatch")
	}
	if err := validateCertificateTopic(msg.SigningCertURL, expectedTopicARN); err != nil {
		return Message{}, err
	}
	canonical, err := canonicalString(msg)
	if err != nil {
		return Message{}, err
	}
	sig, err := base64.StdEncoding.DecodeString(msg.Signature)
	if err != nil || len(sig) == 0 || len(sig) > 1024 {
		return Message{}, errors.New("sns: invalid signature encoding")
	}
	var digest []byte
	var hash crypto.Hash
	switch msg.SignatureVersion {
	case "1":
		sum := sha1.Sum([]byte(canonical)) // #nosec G401 -- required by SNS version 1.
		digest, hash = sum[:], crypto.SHA1
	case "2":
		sum := sha256.Sum256([]byte(canonical))
		digest, hash = sum[:], crypto.SHA256
	default:
		return Message{}, errors.New("sns: unsupported signature version")
	}
	key, err := v.signingKey(ctx, msg.SigningCertURL, expectedTopicARN)
	if err != nil {
		return Message{}, err
	}
	if err := rsa.VerifyPKCS1v15(key, hash, digest, sig); err != nil {
		return Message{}, errors.New("sns: signature verification failed")
	}
	return msg, nil
}

// Confirm follows a signed SubscriptionConfirmation URL after applying the same
// HTTPS, SNS-host, and topic-region constraints as certificate retrieval.
func (v *Verifier) Confirm(ctx context.Context, rawURL, expectedTopicARN string) error {
	if err := validateConfirmationTopic(rawURL, expectedTopicARN); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return errors.New("sns: invalid confirmation URL")
	}
	resp, err := v.client().Do(req)
	if err != nil {
		return errors.New("sns: confirm subscription request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("sns: confirm subscription: status %d", resp.StatusCode)
	}
	return nil
}

func (v *Verifier) signingKey(ctx context.Context, rawURL, expectedTopicARN string) (*rsa.PublicKey, error) {
	if err := validateSNSURL(rawURL, true); err != nil {
		return nil, err
	}
	now := v.now()
	v.mu.Lock()
	if v.cache == nil {
		v.cache = make(map[string]cachedKey)
	}
	if v.topics == nil {
		v.topics = make(map[string]*topicFetchState)
	}
	if v.fetchSlots == nil {
		v.fetchSlots = make(chan struct{}, maxConcurrentCertificateFetches)
	}
	for key, entry := range v.cache {
		if !now.Before(entry.expiresAt) {
			delete(v.cache, key)
		}
	}
	v.expireIdleTopicStatesLocked(now)
	if entry, ok := v.cache[rawURL]; ok {
		if state := v.topics[expectedTopicARN]; state != nil {
			state.lastUsed = now
		}
		v.mu.Unlock()
		return entry.key, nil
	}
	state, err := v.topicStateLocked(expectedTopicARN, now)
	if err != nil {
		v.mu.Unlock()
		return nil, err
	}
	for key, expiresAt := range state.failures {
		if !now.Before(expiresAt) {
			delete(state.failures, key)
		}
	}
	if _, failed := state.failures[rawURL]; failed {
		v.mu.Unlock()
		return nil, errors.New("sns: signing certificate temporarily unavailable")
	}
	if state.fetchWindow.IsZero() || !now.Before(state.fetchWindow.Add(certificateFetchWindow)) {
		state.fetchWindow, state.fetches = now, 0
	}
	if state.fetches >= maxCertificateFetches {
		v.mu.Unlock()
		return nil, errors.New("sns: signing certificate fetch budget exhausted")
	}
	if state.inFlight >= maxConcurrentFetchesPerTopic {
		v.mu.Unlock()
		return nil, errors.New("sns: signing certificate fetch already in progress")
	}
	state.inFlight++
	slots := v.fetchSlots
	v.mu.Unlock()

	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		v.finishCertificateReservation(expectedTopicARN)
		return nil, errors.New("sns: signing certificate fetch capacity wait canceled")
	}
	defer v.finishCertificateFetch(expectedTopicARN, slots)

	// A different topic may have populated the shared trusted-certificate cache
	// while this fair global slot was queued.
	now = v.now()
	v.mu.Lock()
	if entry, ok := v.cache[rawURL]; ok && now.Before(entry.expiresAt) {
		state.lastUsed = now
		v.mu.Unlock()
		return entry.key, nil
	}
	state.lastUsed = now
	if state.fetchWindow.IsZero() || !now.Before(state.fetchWindow.Add(certificateFetchWindow)) {
		state.fetchWindow, state.fetches = now, 0
	}
	state.fetches++
	v.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		v.rememberFailure(expectedTopicARN, rawURL, now)
		return nil, errors.New("sns: invalid certificate URL")
	}
	resp, err := v.client().Do(req)
	if err != nil {
		v.rememberFailure(expectedTopicARN, rawURL, now)
		return nil, errors.New("sns: fetch signing certificate failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		v.rememberFailure(expectedTopicARN, rawURL, now)
		return nil, errors.New("sns: signing certificate unavailable")
	}
	pemBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxCertificateBytes+1))
	if err != nil || len(pemBytes) > maxCertificateBytes {
		v.rememberFailure(expectedTopicARN, rawURL, now)
		return nil, errors.New("sns: invalid signing certificate response")
	}
	certs, err := parseCertificates(pemBytes)
	if err != nil {
		v.rememberFailure(expectedTopicARN, rawURL, now)
		return nil, err
	}
	leaf := certs[0]
	intermediates := x509.NewCertPool()
	for _, cert := range certs[1:] {
		intermediates.AddCert(cert)
	}
	opts := x509.VerifyOptions{
		Roots: v.Roots, Intermediates: intermediates,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}, CurrentTime: now,
	}
	_, err = leaf.Verify(opts)
	var unknown x509.UnknownAuthorityError
	if errors.As(err, &unknown) && leaf.VerifyHostname("sns.amazonaws.com") == nil {
		// Some SNS endpoints return just the signing leaf. A downloaded
		// issuer can complete the chain but must never become a trust anchor.
		if issuer := v.amazonIssuer(ctx, leaf); issuer != nil {
			intermediates.AddCert(issuer)
			_, err = leaf.Verify(opts)
		}
	}
	if err != nil {
		v.rememberFailure(expectedTopicARN, rawURL, now)
		return nil, errors.New("sns: signing certificate is not trusted")
	}
	key, ok := leaf.PublicKey.(*rsa.PublicKey)
	if !ok || key.N.BitLen() < 2048 {
		v.rememberFailure(expectedTopicARN, rawURL, now)
		return nil, errors.New("sns: signing certificate has invalid RSA key")
	}
	expires := now.Add(certificateCacheTTL)
	if leaf.NotAfter.Before(expires) {
		expires = leaf.NotAfter
	}
	v.mu.Lock()
	for len(v.cache) >= maxCertificateKeys {
		var evict string
		var earliest time.Time
		for candidate, entry := range v.cache {
			if evict == "" || entry.expiresAt.Before(earliest) {
				evict, earliest = candidate, entry.expiresAt
			}
		}
		delete(v.cache, evict)
	}
	delete(state.failures, rawURL)
	v.cache[rawURL] = cachedKey{key: key, expiresAt: expires}
	v.mu.Unlock()
	return key, nil
}

// Only recognize Amazon Trust's numbered RSA issuers. Never fetch an
// arbitrary URL from a certificate. Build the HTTPS URL from the issuer ID.
var issuerPattern = regexp.MustCompile(`^https?://crt[.](r2m[0-9]{2})[.]amazontrust[.]com/(r2m[0-9]{2})[.]cer$`)

func (v *Verifier) amazonIssuer(ctx context.Context, leaf *x509.Certificate) *x509.Certificate {
	if len(leaf.IssuingCertificateURL) != 1 {
		return nil
	}
	m := issuerPattern.FindStringSubmatch(leaf.IssuingCertificateURL[0])
	if m == nil || m[1] != m[2] {
		return nil
	}
	issuerURL := "https://crt." + m[1] + ".amazontrust.com/" + m[1] + ".cer"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, issuerURL, nil)
	if err != nil {
		return nil
	}
	resp, err := v.client().Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	der, err := io.ReadAll(io.LimitReader(resp.Body, maxCertificateBytes+1))
	if err != nil || len(der) > maxCertificateBytes {
		return nil
	}
	issuer, err := x509.ParseCertificate(der)
	if err != nil || !issuer.IsCA || leaf.CheckSignatureFrom(issuer) != nil {
		return nil
	}
	return issuer
}

func (v *Verifier) expireIdleTopicStatesLocked(now time.Time) {
	for topic, state := range v.topics {
		if state == nil ||
			(state.inFlight == 0 && !now.Before(state.lastUsed.Add(topicStateIdleTTL))) {
			delete(v.topics, topic)
		}
	}
}

func (v *Verifier) topicStateLocked(expectedTopicARN string, now time.Time) (*topicFetchState, error) {
	if state := v.topics[expectedTopicARN]; state != nil {
		if state.failures == nil {
			state.failures = make(map[string]time.Time)
		}
		state.lastUsed = now
		return state, nil
	}

	for len(v.topics) >= maxTopicFetchStates {
		var evict string
		var oldest time.Time
		for topic, state := range v.topics {
			if state.inFlight != 0 {
				continue
			}
			if evict == "" || state.lastUsed.Before(oldest) ||
				(state.lastUsed.Equal(oldest) && topic < evict) {
				evict, oldest = topic, state.lastUsed
			}
		}
		if evict == "" {
			return nil, ErrTopicStateCapacity
		}
		delete(v.topics, evict)
	}

	state := &topicFetchState{
		failures: make(map[string]time.Time),
		lastUsed: now,
	}
	v.topics[expectedTopicARN] = state
	return state, nil
}

func (v *Verifier) finishCertificateReservation(expectedTopicARN string) {
	now := v.now()
	v.mu.Lock()
	if state := v.topics[expectedTopicARN]; state != nil && state.inFlight > 0 {
		state.inFlight--
		state.lastUsed = now
	}
	v.mu.Unlock()
}

func (v *Verifier) finishCertificateFetch(expectedTopicARN string, slots chan struct{}) {
	<-slots
	v.finishCertificateReservation(expectedTopicARN)
}

func (v *Verifier) rememberFailure(expectedTopicARN, rawURL string, now time.Time) {
	v.mu.Lock()
	state := v.topics[expectedTopicARN]
	if state == nil {
		v.mu.Unlock()
		return
	}
	if state.failures == nil {
		state.failures = make(map[string]time.Time)
	}
	for len(state.failures) >= maxCertificateFailures {
		var evict string
		var earliest time.Time
		for candidate, expiresAt := range state.failures {
			if evict == "" || expiresAt.Before(earliest) {
				evict, earliest = candidate, expiresAt
			}
		}
		delete(state.failures, evict)
	}
	state.failures[rawURL] = now.Add(certificateFailureTTL)
	state.lastUsed = now
	v.mu.Unlock()
}

func (v *Verifier) client() httpDoer {
	if v.Client != nil {
		return v.Client
	}
	return New().Client
}

func (v *Verifier) now() time.Time {
	if v.Now != nil {
		return v.Now().UTC()
	}
	return time.Now().UTC()
}

func parseCertificates(raw []byte) ([]*x509.Certificate, error) {
	var certs []*x509.Certificate
	for len(raw) > 0 {
		block, rest := pem.Decode(raw)
		if block == nil {
			break
		}
		raw = rest
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, errors.New("sns: invalid signing certificate")
		}
		certs = append(certs, cert)
	}
	if len(certs) == 0 {
		return nil, errors.New("sns: invalid signing certificate")
	}
	return certs, nil
}

func validateSNSURL(raw string, certificate bool) error {
	if len(raw) == 0 || len(raw) > 8192 || (certificate && len(raw) > 1024) {
		return errors.New("sns: URL length is invalid")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawFragment != "" || u.Fragment != "" {
		return errors.New("sns: URL must be HTTPS")
	}
	if u.Host == "" || u.Host != u.Hostname() || !snsHostPattern.MatchString(strings.ToLower(u.Hostname())) {
		return errors.New("sns: URL host is not allowed")
	}
	if certificate && (!certPathPattern.MatchString(u.EscapedPath()) || u.RawQuery != "") {
		return errors.New("sns: certificate URL path is not allowed")
	}
	return nil
}

func validateCertificateTopic(rawURL, topicARN string) error {
	if err := validateSNSURL(rawURL, true); err != nil {
		return err
	}
	return validateURLTopicRegion(rawURL, topicARN)
}

func validateConfirmationTopic(rawURL, topicARN string) error {
	if err := validateSNSURL(rawURL, false); err != nil {
		return err
	}
	return validateURLTopicRegion(rawURL, topicARN)
}

func validateURLTopicRegion(rawURL, topicARN string) error {
	parts := strings.Split(topicARN, ":")
	if len(parts) != 6 || parts[0] != "arn" || parts[2] != "sns" || parts[3] == "" {
		return errors.New("sns: invalid expected topic")
	}
	host := "sns." + parts[3] + ".amazonaws.com"
	if parts[1] == "aws-cn" {
		host += ".cn"
	} else if parts[1] != "aws" && parts[1] != "aws-us-gov" {
		return errors.New("sns: invalid expected topic partition")
	}
	u, err := url.Parse(rawURL)
	if err != nil || !strings.EqualFold(u.Hostname(), host) {
		return errors.New("sns: URL region does not match topic")
	}
	return nil
}

func canonicalString(msg Message) (string, error) {
	var fields [][2]string
	switch msg.Type {
	case "Notification":
		fields = append(fields, [2]string{"Message", msg.Message}, [2]string{"MessageId", msg.MessageID})
		if msg.Subject != nil {
			fields = append(fields, [2]string{"Subject", *msg.Subject})
		}
		fields = append(fields,
			[2]string{"Timestamp", msg.Timestamp},
			[2]string{"TopicArn", msg.TopicARN},
			[2]string{"Type", msg.Type},
		)
	case "SubscriptionConfirmation", "UnsubscribeConfirmation":
		fields = [][2]string{
			{"Message", msg.Message}, {"MessageId", msg.MessageID},
			{"SubscribeURL", msg.SubscribeURL}, {"Timestamp", msg.Timestamp},
			{"Token", msg.Token}, {"TopicArn", msg.TopicARN}, {"Type", msg.Type},
		}
	default:
		return "", errors.New("sns: unsupported message type")
	}
	for _, field := range fields {
		if field[1] == "" || strings.ContainsRune(field[0], '\n') {
			return "", errors.New("sns: signed envelope is missing a required field")
		}
	}
	var b strings.Builder
	for _, field := range fields {
		b.WriteString(field[0])
		b.WriteByte('\n')
		b.WriteString(field[1])
		b.WriteByte('\n')
	}
	return b.String(), nil
}
