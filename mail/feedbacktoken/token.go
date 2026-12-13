// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package feedbacktoken contains the signed RFC 8058 one-click unsubscribe contract.
package feedbacktoken

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"time"

	"uuid"

	"github.com/golang-jwt/jwt/v5"
)

// Claims is embedded in Corbie one-click unsubscribe URLs.
type Claims struct {
	TenantID   string   `json:"tenant_id"`
	ListenerID string   `json:"listener_id"`
	Recipient  string   `json:"recipient"`
	StreamType string   `json:"stream_type"`
	MessageRef string   `json:"message_ref,omitempty"`
	TaskID     string   `json:"task_id,omitempty"`
	TenantURLs []string `json:"tenant_urls,omitempty"`
	jwt.RegisteredClaims
}

// Signer signs and verifies feedback tokens.
type Signer struct {
	baseURL  string
	issuer   string
	audience string
	ttl      time.Duration
	kid      string
	secret   []byte
	keys     []Key
}

// DefaultTokenTTLSeconds is the lifetime of a signed token when Options sets none: 180 days.
const DefaultTokenTTLSeconds = 15552000

// Key is one HMAC signing key, identified by its kid.
type Key struct {
	KID    string
	Secret string
}

// Options configures a Signer. The caller resolves them, usually from config's
// smtp_feedback.one_click section, with the secrets already read.
type Options struct {
	BaseURL         string
	TokenIssuer     string
	TokenAudience   string
	TokenTTLSeconds int
	// ActiveKID names the key in Keys that signs new tokens; every key in Keys verifies.
	ActiveKID string
	Keys      []Key
}

// NewSigner creates a signer from resolved one-click settings.
func NewSigner(cfg Options) (*Signer, error) {
	kid := strings.TrimSpace(cfg.ActiveKID)
	if kid == "" {
		return nil, fmt.Errorf("feedback token active kid is empty")
	}
	var secret string
	for _, key := range cfg.Keys {
		if strings.TrimSpace(key.KID) == kid {
			secret = key.Secret
			break
		}
	}
	if strings.TrimSpace(secret) == "" {
		return nil, fmt.Errorf("feedback token active kid %q not found", kid)
	}
	ttlSeconds := cfg.TokenTTLSeconds
	if ttlSeconds <= 0 {
		ttlSeconds = DefaultTokenTTLSeconds
	}
	return &Signer{
		baseURL:  strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/"),
		issuer:   strings.TrimSpace(cfg.TokenIssuer),
		audience: strings.TrimSpace(cfg.TokenAudience),
		ttl:      time.Duration(ttlSeconds) * time.Second,
		kid:      kid,
		secret:   []byte(secret),
		keys:     cfg.Keys,
	}, nil
}

// BaseURL returns the configured public base URL used to mint one-click
// unsubscribe links. It reports the handler's own configured value and does
// not read request state.
func (s *Signer) BaseURL() string { return s.baseURL }

// TokenTTL returns the configured lifetime applied to newly signed feedback
// tokens. A nil signer or non-positive TTL reports zero duration.
func (s *Signer) TokenTTL() time.Duration {
	if s == nil || s.ttl <= 0 {
		return 0
	}
	return s.ttl
}

// Sign returns a compact HS256 token.
func (s *Signer) Sign(now time.Time, claims Claims) (string, error) {
	if s == nil {
		return "", fmt.Errorf("feedback token signer is nil")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if strings.TrimSpace(claims.ID) == "" {
		claims.ID = uuid.New().String()
	}
	claims.Issuer = s.issuer
	claims.Audience = jwt.ClaimStrings{s.audience}
	claims.IssuedAt = jwt.NewNumericDate(now.UTC())
	claims.ExpiresAt = jwt.NewNumericDate(now.UTC().Add(s.ttl))
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	token.Header["kid"] = s.kid
	return token.SignedString(s.secret)
}

// NewDeliveryToken returns a compact local-part-safe token for DSN/ARF
// correlation. It is intentionally opaque; durable lookup uses TokenHash.
func (s *Signer) NewDeliveryToken() (string, []byte, error) {
	if s == nil {
		return "", nil, fmt.Errorf("feedback token signer is nil")
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", nil, fmt.Errorf("generate feedback delivery token: %w", err)
	}
	nonceText := base64.RawURLEncoding.EncodeToString(nonce[:])
	kid := strings.TrimSpace(s.kid)
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(kid))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(nonceText))
	sig := mac.Sum(nil)[:16]
	token := kid + "." + nonceText + "." + base64.RawURLEncoding.EncodeToString(sig)
	return token, DeliveryTokenHash(token), nil
}

// VerifyDeliveryToken validates a compact DSN/ARF correlation token.
func (s *Signer) VerifyDeliveryToken(tokenString string) error {
	if s == nil {
		return fmt.Errorf("feedback token signer is nil")
	}
	kid, nonce, sig, err := splitDeliveryToken(tokenString)
	if err != nil {
		return err
	}
	key, err := signingKeyByKID(s.keys, kid)
	if err != nil {
		return err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(kid))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(nonce))
	expected := mac.Sum(nil)[:16]
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return fmt.Errorf("decode feedback delivery token signature: %w", err)
	}
	if !hmac.Equal(got, expected) {
		return fmt.Errorf("feedback delivery token signature mismatch")
	}
	return nil
}

// DeliveryTokenHash returns the stable lookup key stored in Postgres.
func DeliveryTokenHash(tokenString string) []byte {
	sum := sha256.Sum256([]byte(strings.TrimSpace(tokenString)))
	return sum[:]
}

func splitDeliveryToken(tokenString string) (string, string, string, error) {
	parts := strings.Split(strings.TrimSpace(tokenString), ".")
	if len(parts) != 3 {
		return "", "", "", fmt.Errorf("feedback delivery token must have three parts")
	}
	if slices.Contains(parts, "") {
		return "", "", "", fmt.Errorf("feedback delivery token contains an empty part")
	}
	if _, err := base64.RawURLEncoding.DecodeString(parts[1]); err != nil {
		return "", "", "", fmt.Errorf("decode feedback delivery token nonce: %w", err)
	}
	return parts[0], parts[1], parts[2], nil
}

// Verify validates and returns a feedback token's claims.
func (s *Signer) Verify(tokenString string) (*Claims, error) {
	if s == nil {
		return nil, fmt.Errorf("feedback token signer is nil")
	}
	claims := &Claims{}
	token, err := jwt.ParseWithClaims(tokenString, claims, func(token *jwt.Token) (any, error) {
		if token.Method != jwt.SigningMethodHS256 {
			return nil, fmt.Errorf("unexpected feedback token alg %q", token.Method.Alg())
		}
		kid, _ := token.Header["kid"].(string)
		return signingKeyByKID(s.keys, kid)
	}, jwt.WithIssuer(s.issuer), jwt.WithAudience(s.audience), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if err != nil {
		return nil, err
	}
	if !token.Valid {
		return nil, fmt.Errorf("feedback token is invalid")
	}
	return claims, nil
}

func signingKeyByKID(keys []Key, kid string) ([]byte, error) {
	kid = strings.TrimSpace(kid)
	if kid == "" {
		return nil, fmt.Errorf("feedback token missing kid")
	}
	for _, key := range keys {
		if key.KID == kid {
			return []byte(key.Secret), nil
		}
	}
	return nil, fmt.Errorf("feedback token kid %q is unknown", kid)
}
