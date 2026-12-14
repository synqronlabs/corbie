// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package signin is how a person signs in (docs/concepts/identity/signing-in.md): the dashboard sends
// the browser to a provider through the control plane, the control plane verifies the provider's
// answer, finds or creates the user by (issuer, subject), and hands the dashboard a one-time code.
// The dashboard's server redeems the code with the PKCE verifier of the challenge it started with,
// and only then is a session created, so no session token ever appears in a URL or rests in the
// store. Linking a method to a signed-in user works the same way: the callback mints a one-time
// link code, and the method is attached only when the session that started the link redeems it
// with its verifier.
package signin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"time"

	"uuid"

	"corbie.sh/identity"
	"corbie.sh/telemetry"
)

// How long each step may take.
const (
	// stateTTL bounds the time between starting and the provider's callback.
	stateTTL = 10 * time.Minute
	// CodeTTL is the one-time code's lifetime, decided with the operator on 2026-11-30.
	CodeTTL = 60 * time.Second
)

// The keys under which the store keeps each kind of entry; the store hashes the rest.
const (
	stateKey = "state:"
	codeKey  = "code:"
	linkKey  = "link:"
)

// The sign-in errors.
var (
	// ErrUnknownProvider is a provider the installation does not offer.
	ErrUnknownProvider = errors.New("signin: unknown provider")
	// ErrReturnURL is a return URL that is not one of the configured dashboard URLs.
	ErrReturnURL = errors.New("signin: return_to is not a configured dashboard URL")
	// ErrState is a callback whose state is unknown, expired, used, or for another provider.
	ErrState = errors.New("signin: unknown or expired sign-in state")
	// ErrCode is a one-time code that is unknown, expired, used, or redeemed with the wrong
	// verifier.
	ErrCode = errors.New("signin: unknown, expired, or unverified sign-in code")
)

// Users finds or creates the user a provider's claims name, and attaches a provider identity to a
// signed-in user. *Accounts implements it.
type Users interface {
	SignIn(ctx context.Context, claims Claims) (userID, identityID uuid.UUID, err error)
	Link(ctx context.Context, userID uuid.UUID, claims Claims) (identityID uuid.UUID, err error)
}

// Sessions creates a session. *identity.Sessions implements it.
type Sessions interface {
	Create(ctx context.Context, userID, identityID uuid.UUID) (string, time.Time, error)
}

// Flow runs sign-in.
type Flow struct {
	providers []Provider
	returnTo  []string
	store     Store
	users     Users
	sessions  Sessions
	logger    *slog.Logger
}

// NewFlow returns the Flow. returnTo lists the exact URLs sign-in may return the browser to.
func NewFlow(providers []Provider, returnTo []string, store Store, users Users, sessions Sessions, logger *slog.Logger) (*Flow, error) {
	if store == nil || users == nil || sessions == nil || logger == nil {
		return nil, errors.New("signin: store, users, sessions, and logger are required")
	}
	if len(returnTo) == 0 {
		return nil, errors.New("signin: at least one dashboard URL is required")
	}
	allowed := make([]string, len(returnTo))
	for i, raw := range returnTo {
		normalized, err := normalizeURL(raw)
		if err != nil {
			return nil, fmt.Errorf("signin: dashboard URL %q: %w", raw, err)
		}
		allowed[i] = normalized
	}
	return &Flow{providers: providers, returnTo: allowed, store: store, users: users, sessions: sessions, logger: logger}, nil
}

// Providers are the providers offered, in configuration order.
func (f *Flow) Providers() []Provider { return f.providers }

// pending is the state kept between start and callback.
type pending struct {
	Provider  string `json:"provider"`
	Nonce     string `json:"nonce"`
	Verifier  string `json:"verifier"`
	Challenge string `json:"challenge"`
	ReturnTo  string `json:"return_to"`
	// LinkUserID is set when the browser is linking a method to a signed-in user rather than
	// signing in. The callback then mints a link code instead of a sign-in code.
	LinkUserID *uuid.UUID `json:"link_user_id,omitempty"`
}

// signedIn is what a one-time code redeems: who signed in and the dashboard's challenge.
type signedIn struct {
	UserID     uuid.UUID `json:"user_id"`
	IdentityID uuid.UUID `json:"identity_id"`
	Challenge  string    `json:"challenge"`
}

// linking is what a one-time link code redeems: the user who started the link, the provider's
// verified claims, and the dashboard's challenge.
type linking struct {
	UserID    uuid.UUID `json:"user_id"`
	Claims    Claims    `json:"claims"`
	Challenge string    `json:"challenge"`
}

// Start returns the provider URL to send the browser to. challenge is the dashboard's S256 PKCE
// challenge, which its server must answer when it redeems the code.
func (f *Flow) Start(ctx context.Context, providerID, returnTo, challenge string) (string, error) {
	return f.start(ctx, providerID, returnTo, challenge, nil)
}

// StartLink returns the provider URL to send a signed-in user to. The callback mints a one-time
// link code instead of signing in; FinishLink attaches the method once userID redeems it with the
// verifier of challenge. Nothing is attached at the callback, so a provider URL started by one user
// and opened by another's browser cannot attach the other's method to the first user's account.
func (f *Flow) StartLink(ctx context.Context, providerID, returnTo, challenge string, userID uuid.UUID) (string, error) {
	return f.start(ctx, providerID, returnTo, challenge, &userID)
}

func (f *Flow) start(ctx context.Context, providerID, returnTo, challenge string, linkUserID *uuid.UUID) (string, error) {
	provider, err := f.provider(providerID)
	if err != nil {
		return "", err
	}
	returnTo, err = f.ValidateReturnTo(returnTo)
	if err != nil {
		return "", err
	}
	state, nonce, verifier := random(), random(), random()
	location, err := provider.AuthURL(ctx, state, nonce, s256(verifier))
	if err != nil {
		return "", err
	}
	entry := pending{
		Provider: providerID, Nonce: nonce, Verifier: verifier, Challenge: challenge,
		ReturnTo: returnTo, LinkUserID: linkUserID,
	}
	if err := f.put(ctx, stateKey+state, entry, stateTTL); err != nil {
		return "", err
	}
	return location, nil
}

// ValidateReturnTo returns the normalized URL when it is one of the configured dashboard URLs.
func (f *Flow) ValidateReturnTo(raw string) (string, error) {
	normalized, err := normalizeURL(raw)
	if err != nil || !slices.Contains(f.returnTo, normalized) {
		return "", ErrReturnURL
	}
	return normalized, nil
}

// MintCode stores a one-time sign-in code for the user and identity, bound to the dashboard's PKCE
// challenge, and returns it. A passkey sign-in uses it so exchange and its binding are unchanged.
func (f *Flow) MintCode(ctx context.Context, userID, identityID uuid.UUID, challenge string) (string, error) {
	oneTime, _, err := identity.NewToken(identity.PrefixSignIn)
	if err != nil {
		return "", err
	}
	if err := f.put(ctx, codeKey+oneTime, signedIn{UserID: userID, IdentityID: identityID, Challenge: challenge}, CodeTTL); err != nil {
		return "", err
	}
	return oneTime, nil
}

// Callback completes the provider's part and returns where to send the browser: the dashboard's
// return URL with a one-time code, or with an error when the provider or the person was refused.
// An unknown state is an error, since there is no return URL to send it to.
func (f *Flow) Callback(ctx context.Context, providerID, state, code, providerError string) (string, error) {
	var entry pending
	if err := f.take(ctx, stateKey+state, &entry); err != nil {
		return "", err
	}
	if entry.Provider != providerID {
		return "", ErrState
	}
	provider, err := f.provider(providerID)
	if err != nil {
		return "", err
	}
	if providerError != "" || code == "" {
		f.log(ctx).InfoContext(ctx, "sign-in refused by the provider", "provider", providerID, "error", providerError)
		return withQuery(entry.ReturnTo, "error", "access_denied"), nil
	}
	claims, err := provider.Exchange(ctx, code, entry.Verifier, entry.Nonce)
	if err != nil {
		f.log(ctx).WarnContext(ctx, "sign-in exchange failed", "provider", providerID, "err", err)
		return withQuery(entry.ReturnTo, "error", "access_denied"), nil
	}
	if entry.LinkUserID != nil {
		linkCode, err := f.mintLinkCode(ctx, linking{UserID: *entry.LinkUserID, Claims: claims, Challenge: entry.Challenge})
		if err != nil {
			return "", err
		}
		return withQuery(entry.ReturnTo, "link_code", linkCode), nil
	}
	userID, identityID, err := f.users.SignIn(ctx, claims)
	if errors.Is(err, identity.ErrUnauthenticated) {
		f.log(ctx).InfoContext(ctx, "sign-in refused for a disabled user", "provider", providerID)
		return withQuery(entry.ReturnTo, "error", "access_denied"), nil
	}
	if errors.Is(err, identity.ErrSignUpClosed) {
		f.log(ctx).InfoContext(ctx, "sign-up refused by the sign-up mode", "provider", providerID)
		return withQuery(entry.ReturnTo, "error", "sign_up_closed"), nil
	}
	if err != nil {
		return "", err
	}
	oneTime, err := f.MintCode(ctx, userID, identityID, entry.Challenge)
	if err != nil {
		return "", err
	}
	return withQuery(entry.ReturnTo, "code", oneTime), nil
}

// Exchange redeems a one-time code, once, with the PKCE verifier of the challenge sign-in started
// with, and creates the session. It returns the session token, shown once, and its expiry.
func (f *Flow) Exchange(ctx context.Context, code, verifier string) (string, time.Time, error) {
	var entry signedIn
	if err := f.take(ctx, codeKey+code, &entry); err != nil {
		if errors.Is(err, ErrState) {
			return "", time.Time{}, ErrCode
		}
		return "", time.Time{}, err
	}
	if subtle.ConstantTimeCompare([]byte(s256(verifier)), []byte(entry.Challenge)) != 1 {
		return "", time.Time{}, ErrCode
	}
	return f.sessions.Create(ctx, entry.UserID, entry.IdentityID)
}

// FinishLink redeems a one-time link code, once, for userID with the PKCE verifier of the challenge
// the link started with, and attaches the method. A code started by another user is ErrCode, the
// same as an unknown one.
func (f *Flow) FinishLink(ctx context.Context, userID uuid.UUID, code, verifier string) (uuid.UUID, error) {
	var entry linking
	if err := f.take(ctx, linkKey+code, &entry); err != nil {
		if errors.Is(err, ErrState) {
			return uuid.Nil(), ErrCode
		}
		return uuid.Nil(), err
	}
	if subtle.ConstantTimeCompare([]byte(s256(verifier)), []byte(entry.Challenge)) != 1 || entry.UserID != userID {
		return uuid.Nil(), ErrCode
	}
	identityID, err := f.users.Link(ctx, userID, entry.Claims)
	if err != nil {
		f.log(ctx).WarnContext(ctx, "linking a sign-in method failed", "provider_kind", entry.Claims.Kind, "err", err)
		return uuid.Nil(), err
	}
	return identityID, nil
}

func (f *Flow) mintLinkCode(ctx context.Context, entry linking) (string, error) {
	oneTime, _, err := identity.NewToken(identity.PrefixSignIn)
	if err != nil {
		return "", err
	}
	if err := f.put(ctx, linkKey+oneTime, entry, CodeTTL); err != nil {
		return "", err
	}
	return oneTime, nil
}

func (f *Flow) provider(id string) (Provider, error) {
	for _, p := range f.providers {
		if p.ID() == id {
			return p, nil
		}
	}
	return nil, ErrUnknownProvider
}

func (f *Flow) put(ctx context.Context, key string, value any, ttl time.Duration) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("signin: encode: %w", err)
	}
	return f.store.Put(ctx, key, data, ttl)
}

// take reads an entry once; one that is missing is ErrState.
func (f *Flow) take(ctx context.Context, key string, into any) error {
	data, err := f.store.Take(ctx, key)
	if errors.Is(err, ErrMissing) {
		return ErrState
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("signin: decode: %w", err)
	}
	return nil
}

func (f *Flow) log(ctx context.Context) *slog.Logger { return telemetry.LoggerWithTrace(f.logger, ctx) }

// random is 256 random bits, URL-safe: a state, a nonce, or a PKCE verifier.
func random() string {
	var raw [32]byte
	_, _ = rand.Read(raw[:]) // crypto/rand.Read never fails (Go 1.24 and later).
	return base64.RawURLEncoding.EncodeToString(raw[:])
}

// s256 is the PKCE S256 challenge of a verifier (RFC 7636).
func s256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// normalizeURL is the URL as url.URL prints it, so equal URLs compare equal however they arrive.
func normalizeURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

// withQuery adds one parameter to a URL that is known to parse: a configured dashboard URL.
func withQuery(raw, key, value string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	q.Set(key, value)
	u.RawQuery = q.Encode()
	return u.String()
}
