package signin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/zitadel/oidc/v3/pkg/client/rp"
	"github.com/zitadel/oidc/v3/pkg/oidc"
	"golang.org/x/oauth2"
)

// Claims are what a provider says about the person who signed in. Identity is (Issuer, Subject),
// never the email.
type Claims struct {
	Issuer        string
	Subject       string
	Kind          string
	Email         string
	EmailVerified bool
	Name          string
}

// Provider is one way to sign in.
type Provider interface {
	ID() string
	Kind() string
	DisplayName() string
	// AuthURL is where the browser goes to sign in, carrying the state, the nonce, and the
	// provider's own PKCE challenge. It fails while the provider cannot be reached.
	AuthURL(ctx context.Context, state, nonce, challenge string) (string, error)
	// Exchange redeems the provider's code with its PKCE verifier and returns verified claims.
	Exchange(ctx context.Context, code, verifier, nonce string) (Claims, error)
}

// ProviderConfig is one configured provider.
type ProviderConfig struct {
	ID           string
	Kind         string
	DisplayName  string
	Issuer       string
	ClientID     string
	ClientSecret string
	Scopes       []string
	// RedirectURI is this provider's callback on the control plane.
	RedirectURI string
	// HTTPClient talks to the provider; nil uses http.DefaultClient.
	HTTPClient *http.Client
}

type nonceKey struct{}

// ErrProviderUnavailable is a provider whose issuer could not be discovered; sign-in through it
// waits until it can be.
var ErrProviderUnavailable = errors.New("signin: the provider cannot be reached")

// oidcProvider is the generic OpenID Connect relying party, through zitadel/oidc's rp package. It
// discovers its issuer when first used and again after a failure, so a provider that is down
// blocks only new sign-ins through it, never the control plane's start.
type oidcProvider struct {
	cfg ProviderConfig
	mu  sync.Mutex
	rp  rp.RelyingParty
}

// NewOIDC returns the provider for an OpenID issuer. ID tokens are verified for signature, issuer,
// audience, expiry, and the sign-in's nonce.
func NewOIDC(cfg ProviderConfig) Provider {
	return &oidcProvider{cfg: cfg}
}

// party returns the relying party, discovering the issuer if it has not yet been.
func (p *oidcProvider) party(ctx context.Context) (rp.RelyingParty, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.rp != nil {
		return p.rp, nil
	}
	party, err := discover(ctx, p.cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrProviderUnavailable, p.cfg.ID, err)
	}
	p.rp = party
	return party, nil
}

func discover(ctx context.Context, cfg ProviderConfig) (rp.RelyingParty, error) {
	scopes := cfg.Scopes
	if len(scopes) == 0 {
		scopes = []string{oidc.ScopeOpenID, oidc.ScopeEmail, oidc.ScopeProfile}
	}
	options := []rp.Option{
		rp.WithVerifierOpts(rp.WithNonce(func(ctx context.Context) string {
			nonce, _ := ctx.Value(nonceKey{}).(string)
			return nonce
		})),
		rp.WithSigningAlgsFromDiscovery(),
	}
	if cfg.HTTPClient != nil {
		options = append(options, rp.WithHTTPClient(cfg.HTTPClient))
	}
	return rp.NewRelyingPartyOIDC(ctx, cfg.Issuer, cfg.ClientID, cfg.ClientSecret, cfg.RedirectURI, scopes, options...)
}

func (p *oidcProvider) ID() string          { return p.cfg.ID }
func (p *oidcProvider) Kind() string        { return "oidc" }
func (p *oidcProvider) DisplayName() string { return p.cfg.DisplayName }

func (p *oidcProvider) AuthURL(ctx context.Context, state, nonce, challenge string) (string, error) {
	party, err := p.party(ctx)
	if err != nil {
		return "", err
	}
	return rp.AuthURL(state, party, rp.WithCodeChallenge(challenge), withParam("nonce", nonce)), nil
}

func (p *oidcProvider) Exchange(ctx context.Context, code, verifier, nonce string) (Claims, error) {
	party, err := p.party(ctx)
	if err != nil {
		return Claims{}, err
	}
	tokens, err := rp.CodeExchange[*oidc.IDTokenClaims](context.WithValue(ctx, nonceKey{}, nonce), code, party, rp.WithCodeVerifier(verifier))
	if err != nil {
		return Claims{}, fmt.Errorf("signin: %s code exchange: %w", p.cfg.ID, err)
	}
	if tokens.IDTokenClaims == nil {
		return Claims{}, fmt.Errorf("signin: %s returned no ID token", p.cfg.ID)
	}
	c := tokens.IDTokenClaims
	name := c.Name
	if name == "" {
		name = strings.TrimSpace(c.GivenName + " " + c.FamilyName)
	}
	return Claims{
		Issuer: c.Issuer, Subject: c.Subject, Kind: "oidc",
		Email: c.Email, EmailVerified: bool(c.EmailVerified), Name: name,
	}, nil
}

// withParam adds one query parameter to an authorization URL.
func withParam(key, value string) rp.AuthURLOpt {
	return func() []oauth2.AuthCodeOption { return []oauth2.AuthCodeOption{oauth2.SetAuthURLParam(key, value)} }
}

// GitHub's endpoints and its issuer, which is not an OIDC issuer: GitHub's sign-in is OAuth 2.0,
// and its numeric user ID is the subject.
const (
	githubIssuer   = "https://github.com"
	githubAuthURL  = "https://github.com/login/oauth/authorize"
	githubTokenURL = "https://github.com/login/oauth/access_token" //nolint:gosec // G101: GitHub's public token endpoint URL, not a credential.
	githubAPIURL   = "https://api.github.com"
)

// githubProvider is the GitHub OAuth 2.0 client.
type githubProvider struct {
	cfg    ProviderConfig
	oauth  *oauth2.Config
	apiURL string
	client *http.Client
}

// NewGitHub returns the GitHub provider. Its endpoints may be overridden for tests by setting Issuer
// to a base URL that serves /login/oauth/authorize, /login/oauth/access_token, and the API.
func NewGitHub(cfg ProviderConfig) Provider {
	authURL, tokenURL, apiURL := githubAuthURL, githubTokenURL, githubAPIURL
	if cfg.Issuer != "" && cfg.Issuer != githubIssuer {
		base := strings.TrimSuffix(cfg.Issuer, "/")
		authURL, tokenURL, apiURL = base+"/login/oauth/authorize", base+"/login/oauth/access_token", base+"/api"
	}
	scopes := cfg.Scopes
	if len(scopes) == 0 {
		scopes = []string{"read:user", "user:email"}
	}
	client := cfg.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	return &githubProvider{
		cfg: cfg,
		oauth: &oauth2.Config{
			ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, RedirectURL: cfg.RedirectURI, Scopes: scopes,
			Endpoint: oauth2.Endpoint{AuthURL: authURL, TokenURL: tokenURL},
		},
		apiURL: apiURL, client: client,
	}
}

func (p *githubProvider) ID() string          { return p.cfg.ID }
func (p *githubProvider) Kind() string        { return "github" }
func (p *githubProvider) DisplayName() string { return p.cfg.DisplayName }

func (p *githubProvider) AuthURL(_ context.Context, state, _, challenge string) (string, error) {
	return p.oauth.AuthCodeURL(state, oauth2.SetAuthURLParam("code_challenge", challenge), oauth2.SetAuthURLParam("code_challenge_method", "S256")), nil
}

func (p *githubProvider) Exchange(ctx context.Context, code, verifier, _ string) (Claims, error) {
	token, err := p.oauth.Exchange(context.WithValue(ctx, oauth2.HTTPClient, p.client), code, oauth2.VerifierOption(verifier))
	if err != nil {
		return Claims{}, fmt.Errorf("signin: github code exchange: %w", err)
	}
	var user struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Name  string `json:"name"`
	}
	if err := p.get(ctx, token.AccessToken, "/user", &user); err != nil {
		return Claims{}, err
	}
	if user.ID <= 0 {
		return Claims{}, errors.New("signin: github returned no user ID")
	}
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := p.get(ctx, token.AccessToken, "/user/emails", &emails); err != nil {
		return Claims{}, err
	}
	claims := Claims{Issuer: githubIssuer, Subject: strconv.FormatInt(user.ID, 10), Kind: "github", Name: user.Name}
	if claims.Name == "" {
		claims.Name = user.Login
	}
	// GitHub email addresses are trusted only when GitHub marks them verified.
	for _, e := range emails {
		if e.Primary && e.Verified {
			claims.Email, claims.EmailVerified = e.Email, true
		}
	}
	return claims, nil
}

// get reads one GitHub API resource as JSON.
func (p *githubProvider) get(ctx context.Context, accessToken, path string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.apiURL+path, nil)
	if err != nil {
		return fmt.Errorf("signin: github request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("signin: github %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("signin: github %s answered %d", path, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(into); err != nil {
		return fmt.Errorf("signin: github %s: %w", path, err)
	}
	return nil
}
