// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package signin_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"uuid"

	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/identity"
	"corbie.sh/identity/signin"
)

// memory is a Store in memory, single-use like Valkey's GETDEL.
type memory struct {
	mu      sync.Mutex
	entries map[string][]byte
}

func (m *memory) Put(_ context.Context, key string, value []byte, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries[key] = value
	return nil
}

func (m *memory) Take(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	value, ok := m.entries[key]
	if !ok {
		return nil, signin.ErrMissing
	}
	delete(m.entries, key)
	return value, nil
}

type users struct {
	err       error
	linkErr   error
	seen      []signin.Claims
	linked    []signin.Claims
	linkedFor uuid.UUID
}

func (u *users) SignIn(_ context.Context, claims signin.Claims) (uuid.UUID, uuid.UUID, error) {
	u.seen = append(u.seen, claims)
	return uuid.New(), uuid.New(), u.err
}

func (u *users) Link(_ context.Context, userID uuid.UUID, claims signin.Claims) (uuid.UUID, error) {
	u.linked = append(u.linked, claims)
	u.linkedFor = userID
	return uuid.New(), u.linkErr
}

type sessions struct{ created int }

func (s *sessions) Create(context.Context, uuid.UUID, uuid.UUID) (string, time.Time, error) {
	s.created++
	return "cbs_session", time.Unix(1_800_000_000, 0), nil
}

const dashboard = "https://app.example.com/auth/callback"

func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// issuer is a minimal OpenID provider: discovery, keys, and a token endpoint that signs an ID token
// carrying the nonce the authorization request sent.
type issuer struct {
	server  *httptest.Server
	key     *rsa.PrivateKey
	nonces  map[string]string // code -> nonce
	subject string
	nonce   func(string) string
	// tokenIssuer is the iss claim the token endpoint signs; empty uses the server URL.
	tokenIssuer string
}

func newIssuer(t *testing.T) *issuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	iss := &issuer{key: key, nonces: map[string]string{}, subject: "user-42", nonce: func(n string) string { return n }}
	mux := http.NewServeMux()
	iss.server = httptest.NewServer(mux)
	t.Cleanup(iss.server.Close)
	base := iss.server.URL
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": base, "authorization_endpoint": base + "/authorize", "token_endpoint": base + "/token",
			"jwks_uri": base + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"},
			"response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"},
		})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		require.NotEmpty(t, r.PostForm.Get("code_verifier"), "the code exchange keeps PKCE")
		code := r.PostForm.Get("code")
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
		require.NoError(t, err)
		now := time.Now()
		tokenIssuer := iss.tokenIssuer
		if tokenIssuer == "" {
			tokenIssuer = base
		}
		claims, _ := json.Marshal(map[string]any{
			"iss": tokenIssuer, "sub": iss.subject, "aud": "client", "exp": now.Add(time.Minute).Unix(), "iat": now.Unix(),
			"nonce": iss.nonce(iss.nonces[code]), "email": "ada@example.com", "email_verified": true, "name": "Ada",
		})
		signed, err := signer.Sign(claims)
		require.NoError(t, err)
		idToken, err := signed.CompactSerialize()
		require.NoError(t, err)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "expires_in": 60, "id_token": idToken})
	})
	return iss
}

// authorize plays the browser at the provider: it reads the authorization URL and returns the
// state and a code the token endpoint will honor.
func (iss *issuer) authorize(t *testing.T, authURL string) (state, code string) {
	t.Helper()
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	q := u.Query()
	assert.Equal(t, "S256", q.Get("code_challenge_method"), "the provider leg uses PKCE")
	code = "code-" + q.Get("state")[:8]
	iss.nonces[code] = q.Get("nonce")
	return q.Get("state"), code
}

type fixture struct {
	flow     *signin.Flow
	store    *memory
	users    *users
	sessions *sessions
	issuer   *issuer
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	return newFixtureWith(t, nil)
}

// newFixtureWith builds a flow around one OIDC provider, letting a test set the provider's issuer
// template and the issuer the token endpoint signs.
func newFixtureWith(t *testing.T, configure func(*issuer, *signin.ProviderConfig)) fixture {
	t.Helper()
	iss := newIssuer(t)
	cfg := signin.ProviderConfig{
		ID: "dex", DisplayName: "Dex", Issuer: iss.server.URL, ClientID: "client", ClientSecret: "secret",
		RedirectURI: "https://api.example.com/v1/auth/providers/dex/callback",
	}
	if configure != nil {
		configure(iss, &cfg)
	}
	provider := signin.NewOIDC(cfg)
	f := fixture{store: &memory{entries: map[string][]byte{}}, users: &users{}, sessions: &sessions{}, issuer: iss}
	var err error
	f.flow, err = signin.NewFlow([]signin.Provider{provider}, []string{dashboard}, f.store, f.users, f.sessions, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	return f
}

// signIn runs start and the provider's callback and returns the URL the browser lands on.
func (f fixture) signIn(t *testing.T, verifier string) string {
	t.Helper()
	authURL, err := f.flow.Start(context.Background(), "dex", dashboard, challenge(verifier))
	require.NoError(t, err)
	state, code := f.issuer.authorize(t, authURL)
	landing, err := f.flow.Callback(context.Background(), "dex", state, code, "")
	require.NoError(t, err)
	return landing
}

func TestSignInEndsInASessionOnlyForTheDashboardThatStartedIt(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	verifier := "dashboard-verifier-0123456789-0123456789-0123456789"
	landing, err := url.Parse(f.signIn(t, verifier))
	require.NoError(t, err)
	code := landing.Query().Get("code")
	require.True(t, identity.HasPrefix(code, identity.PrefixSignIn), landing.String())
	require.Len(t, f.users.seen, 1)
	assert.Equal(t, signin.Claims{Issuer: f.issuer.server.URL, Subject: "user-42", Kind: "oidc", Email: "ada@example.com", EmailVerified: true, Name: "Ada"}, f.users.seen[0])
	assert.Zero(t, f.sessions.created, "no session exists until the code is redeemed")

	_, _, err = f.flow.Exchange(ctx, code, "another-verifier-0123456789-0123456789-0123456789")
	require.ErrorIs(t, err, signin.ErrCode, "a code is useless without the dashboard's verifier")
	_, _, err = f.flow.Exchange(ctx, code, verifier)
	require.ErrorIs(t, err, signin.ErrCode, "a failed redemption used the code up")

	code = mustCode(t, f.signIn(t, verifier))
	token, _, err := f.flow.Exchange(ctx, code, verifier)
	require.NoError(t, err)
	assert.Equal(t, "cbs_session", token)
	_, _, err = f.flow.Exchange(ctx, code, verifier)
	require.ErrorIs(t, err, signin.ErrCode, "a code is single-use")
}

// linkVerifier is the dashboard's PKCE verifier in the link tests.
const linkVerifier = "link-verifier-0123456789012345678901234567890123456789"

// startedLink runs a link for userID, with linkVerifier's challenge, through the provider and
// returns the callback's landing URL.
func startedLink(t *testing.T, f fixture, userID uuid.UUID) *url.URL {
	t.Helper()
	ctx := context.Background()
	authURL, err := f.flow.StartLink(ctx, "dex", dashboard, challenge(linkVerifier), userID)
	require.NoError(t, err)
	state, code := f.issuer.authorize(t, authURL)
	landing, err := f.flow.Callback(ctx, "dex", state, code, "")
	require.NoError(t, err)
	parsed, err := url.Parse(landing)
	require.NoError(t, err)
	return parsed
}

func TestLinkingAttachesTheMethodOnlyWhenTheStartingUserRedeemsTheCode(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	userID := uuid.New()
	verifier := linkVerifier
	landing := startedLink(t, f, userID)
	linkCode := landing.Query().Get("link_code")
	require.NotEmpty(t, linkCode)
	assert.Empty(t, landing.Query().Get("code"), "linking mints no sign-in code")
	assert.Empty(t, f.users.linked, "the callback attaches nothing")

	_, err := f.flow.FinishLink(ctx, userID, linkCode, verifier)
	require.NoError(t, err)
	require.Len(t, f.users.linked, 1)
	assert.Equal(t, userID, f.users.linkedFor)
	assert.Equal(t, "user-42", f.users.linked[0].Subject)
	assert.Empty(t, f.users.seen, "linking never creates or finds a user")
	assert.Zero(t, f.sessions.created, "linking mints no session")

	_, err = f.flow.FinishLink(ctx, userID, linkCode, verifier)
	require.ErrorIs(t, err, signin.ErrCode, "a link code is single-use")
	assert.Len(t, f.users.linked, 1)
}

// An attacker who starts a link and gets a victim's browser through the provider must not attach
// the victim's method to the attacker's account, nor the reverse.
func TestLinkingRefusesACodeRedeemedByAnotherUserOrVerifier(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	starter := uuid.New()
	verifier := linkVerifier

	linkCode := startedLink(t, f, starter).Query().Get("link_code")
	_, err := f.flow.FinishLink(ctx, uuid.New(), linkCode, verifier)
	require.ErrorIs(t, err, signin.ErrCode, "another user's session cannot redeem it")

	linkCode = startedLink(t, f, starter).Query().Get("link_code")
	_, err = f.flow.FinishLink(ctx, starter, linkCode, "another-verifier-0123456789012345678901234567890123")
	require.ErrorIs(t, err, signin.ErrCode, "a browser without the verifier cannot redeem it")

	_, err = f.flow.FinishLink(ctx, starter, linkCode, verifier)
	require.ErrorIs(t, err, signin.ErrCode, "a refused attempt spends the code")
	assert.Empty(t, f.users.linked)
}

func TestLinkCodesAndSignInCodesAreNotInterchangeable(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	userID := uuid.New()
	verifier := linkVerifier

	linkCode := startedLink(t, f, userID).Query().Get("link_code")
	_, _, err := f.flow.Exchange(ctx, linkCode, verifier)
	require.ErrorIs(t, err, signin.ErrCode)

	signInCode, err := f.flow.MintCode(ctx, userID, uuid.New(), challenge(verifier))
	require.NoError(t, err)
	_, err = f.flow.FinishLink(ctx, userID, signInCode, verifier)
	require.ErrorIs(t, err, signin.ErrCode)
	assert.Empty(t, f.users.linked)
	assert.Zero(t, f.sessions.created)
}

func TestLinkingRefusesAMethodAlreadyAttached(t *testing.T) {
	f := newFixture(t)
	f.users.linkErr = identity.ErrSignInMethodLinked
	userID := uuid.New()
	verifier := linkVerifier
	linkCode := startedLink(t, f, userID).Query().Get("link_code")
	_, err := f.flow.FinishLink(context.Background(), userID, linkCode, verifier)
	require.ErrorIs(t, err, identity.ErrSignInMethodLinked)
}

func TestSignInRefusesWhatItDidNotStart(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	_, err := f.flow.Start(ctx, "dex", "https://evil.example/steal", challenge("v"))
	require.ErrorIs(t, err, signin.ErrReturnURL)
	_, err = f.flow.Start(ctx, "nobody", dashboard, challenge("v"))
	require.ErrorIs(t, err, signin.ErrUnknownProvider)

	_, err = f.flow.Callback(ctx, "dex", "never-issued", "code", "")
	require.ErrorIs(t, err, signin.ErrState)

	authURL, err := f.flow.Start(ctx, "dex", dashboard, challenge("v"))
	require.NoError(t, err)
	state, code := f.issuer.authorize(t, authURL)
	landing, err := f.flow.Callback(ctx, "dex", state, code, "access_denied")
	require.NoError(t, err)
	assert.Equal(t, "access_denied", mustQuery(t, landing).Get("error"))
	_, err = f.flow.Callback(ctx, "dex", state, code, "")
	require.ErrorIs(t, err, signin.ErrState, "a state is single-use")
}

func TestSignInRefusesAnIDTokenWithAnotherNonce(t *testing.T) {
	f := newFixture(t)
	f.issuer.nonce = func(string) string { return "replayed" }
	landing := f.signIn(t, "v")
	assert.Equal(t, "access_denied", mustQuery(t, landing).Get("error"))
	assert.Empty(t, f.users.seen, "no user is found or created from an unverified token")
}

func TestAnIDTokenIssuerMustMatchTheConfiguredIssuer(t *testing.T) {
	f := newFixture(t)
	f.issuer.tokenIssuer = "https://other.example"
	landing := f.signIn(t, "v")
	assert.Equal(t, "access_denied", mustQuery(t, landing).Get("error"), "a provider without a template verifies its exact issuer")
	assert.Empty(t, f.users.seen)
}

func TestATemplateProviderAcceptsATenantIssuer(t *testing.T) {
	f := newFixtureWith(t, func(iss *issuer, cfg *signin.ProviderConfig) {
		iss.tokenIssuer = iss.server.URL + "/contoso.onmicrosoft.com/v2.0"
		cfg.IssuerTemplate = iss.server.URL + "/{tenantid}/v2.0"
	})
	landing := f.signIn(t, "v")
	require.Len(t, f.users.seen, 1, mustQuery(t, landing).Get("error"))
	assert.Equal(t, f.issuer.server.URL+"/contoso.onmicrosoft.com/v2.0", f.users.seen[0].Issuer)
}

func TestATemplateProviderRefusesANonMatchingIssuer(t *testing.T) {
	f := newFixtureWith(t, func(iss *issuer, cfg *signin.ProviderConfig) {
		iss.tokenIssuer = "https://evil.example/contoso.onmicrosoft.com/v2.0"
		cfg.IssuerTemplate = iss.server.URL + "/{tenantid}/v2.0"
	})
	landing := f.signIn(t, "v")
	assert.Equal(t, "access_denied", mustQuery(t, landing).Get("error"))
	assert.Empty(t, f.users.seen)
}

func TestATemplateProviderStillChecksTheNonce(t *testing.T) {
	f := newFixtureWith(t, func(iss *issuer, cfg *signin.ProviderConfig) {
		iss.nonce = func(string) string { return "replayed" }
		iss.tokenIssuer = iss.server.URL + "/contoso.onmicrosoft.com/v2.0"
		cfg.IssuerTemplate = iss.server.URL + "/{tenantid}/v2.0"
	})
	landing := f.signIn(t, "v")
	assert.Equal(t, "access_denied", mustQuery(t, landing).Get("error"))
	assert.Empty(t, f.users.seen, "a template chooses only the issuer, not the other checks")
}

func TestATemplateProviderRefusesAnUnsafeTenantSegment(t *testing.T) {
	for name, tenant := range map[string]string{
		"empty":   "",
		"slash":   "a/b",
		"dot dot": "..",
		"space":   "a b",
		"query":   "a?b",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixtureWith(t, func(iss *issuer, cfg *signin.ProviderConfig) {
				iss.tokenIssuer = iss.server.URL + "/" + tenant + "/v2.0"
				cfg.IssuerTemplate = iss.server.URL + "/{tenantid}/v2.0"
			})
			landing := f.signIn(t, "v")
			assert.Equal(t, "access_denied", mustQuery(t, landing).Get("error"))
			assert.Empty(t, f.users.seen)
		})
	}
}

func TestSignInRefusesADisabledUser(t *testing.T) {
	f := newFixture(t)
	f.users.err = identity.ErrUnauthenticated
	landing := f.signIn(t, "v")
	assert.Equal(t, "access_denied", mustQuery(t, landing).Get("error"))
	f.users.err = errors.New("database down")
	authURL, err := f.flow.Start(context.Background(), "dex", dashboard, challenge("v"))
	require.NoError(t, err)
	state, code := f.issuer.authorize(t, authURL)
	_, err = f.flow.Callback(context.Background(), "dex", state, code, "")
	require.Error(t, err)
}

func TestAnUnreachableProviderWaitsUntilItCanBeReached(t *testing.T) {
	f := newFixture(t)
	down := signin.NewOIDC(signin.ProviderConfig{ID: "down", Issuer: "http://127.0.0.1:1", ClientID: "c"})
	flow, err := signin.NewFlow([]signin.Provider{down}, []string{dashboard}, f.store, f.users, f.sessions, slog.New(slog.DiscardHandler))
	require.NoError(t, err, "a provider that is down does not stop the control plane")
	_, err = flow.Start(context.Background(), "down", dashboard, challenge("v"))
	require.ErrorIs(t, err, signin.ErrProviderUnavailable)
	assert.Empty(t, f.store.entries, "nothing is kept for a sign-in that could not start")
}

func TestGitHubTrustsOnlyAVerifiedPrimaryEmail(t *testing.T) {
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	mux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		assert.NotEmpty(t, r.PostForm.Get("code_verifier"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"gh","token_type":"bearer"}`))
	})
	mux.HandleFunc("GET /api/user", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":583231,"login":"octocat","name":""}`))
	})
	mux.HandleFunc("GET /api/user/emails", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"email":"spoof@example.com","primary":false,"verified":false},{"email":"octo@example.com","primary":true,"verified":true}]`))
	})
	provider := signin.NewGitHub(signin.ProviderConfig{ID: "github", Issuer: server.URL, ClientID: "c", ClientSecret: "s", HTTPClient: server.Client()})
	claims, err := provider.Exchange(context.Background(), "code", "verifier", "")
	require.NoError(t, err)
	assert.Equal(t, signin.Claims{Issuer: "https://github.com", Subject: "583231", Kind: "github", Email: "octo@example.com", EmailVerified: true, Name: "octocat"}, claims)
}

func mustQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	u, err := url.Parse(raw)
	require.NoError(t, err)
	require.Equal(t, dashboard, u.Scheme+"://"+u.Host+u.Path, "the browser returns to the dashboard")
	return u.Query()
}

func mustCode(t *testing.T, raw string) string {
	t.Helper()
	return mustQuery(t, raw).Get("code")
}

func TestSignInTellsTheDashboardWhenSignUpIsClosed(t *testing.T) {
	f := newFixture(t)
	f.users.err = identity.ErrSignUpClosed
	landing := f.signIn(t, "v")
	assert.Equal(t, "sign_up_closed", mustQuery(t, landing).Get("error"))
	assert.Empty(t, mustQuery(t, landing).Get("code"), "no session for a refused sign-up")
}
