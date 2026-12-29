package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const appTokenRefreshMargin = 5 * time.Minute

// ErrAppNotInstalled marks a repository where the GitHub App is not installed.
var ErrAppNotInstalled = errors.New("github: GitHub App is not installed")

// AppAuthOptions configures GitHub App authentication.
type AppAuthOptions struct {
	// ClientID is the GitHub App client ID, used as the JWT issuer.
	ClientID string
	// AppID is the numeric GitHub App ID, used when ClientID is empty.
	AppID int64
	// PrivateKeyPEM is the PEM-encoded RSA private key for the app.
	PrivateKeyPEM []byte
}

// AppAuth authenticates as a GitHub App and creates installation tokens.
type AppAuth struct {
	issuer string
	key    *rsa.PrivateKey

	mu            sync.Mutex
	installations map[string]int64
	tokens        map[int64]installationToken
	slug          string
}

type installationToken struct {
	token     string
	expiresAt time.Time
}

// NewAppAuth validates GitHub App credentials.
func NewAppAuth(opts AppAuthOptions) (*AppAuth, error) {
	issuer := strings.TrimSpace(opts.ClientID)
	if issuer == "" {
		if opts.AppID <= 0 {
			return nil, errors.New("github: GitHub App client ID or app ID is required")
		}
		issuer = strconv.FormatInt(opts.AppID, 10)
	}
	key, err := parseRSAPrivateKey(opts.PrivateKeyPEM)
	if err != nil {
		return nil, err
	}
	return &AppAuth{
		issuer:        issuer,
		key:           key,
		installations: make(map[string]int64),
		tokens:        make(map[int64]installationToken),
	}, nil
}

func parseRSAPrivateKey(data []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("github: GitHub App private key is not valid PEM")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		if err := key.Validate(); err != nil {
			return nil, fmt.Errorf("github: invalid GitHub App private key: %w", err)
		}
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("github: GitHub App private key must be an RSA private key")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("github: GitHub App private key must be an RSA private key")
	}
	if err := key.Validate(); err != nil {
		return nil, fmt.Errorf("github: invalid GitHub App private key: %w", err)
	}
	return key, nil
}

func (a *AppAuth) jwt(now time.Time) (string, error) {
	header, err := json.Marshal(struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}{Alg: "RS256", Typ: "JWT"})
	if err != nil {
		return "", fmt.Errorf("github: encode GitHub App JWT header: %w", err)
	}
	claims, err := json.Marshal(struct {
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
		Iss string `json:"iss"`
	}{
		Iat: now.Add(-60 * time.Second).Unix(),
		Exp: now.Add(9 * time.Minute).Unix(),
		Iss: a.issuer,
	})
	if err != nil {
		return "", fmt.Errorf("github: encode GitHub App JWT claims: %w", err)
	}

	unsigned := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(unsigned))
	signature, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("github: sign GitHub App JWT: %w", err)
	}
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

func (a *AppAuth) tokenForRepo(ctx context.Context, c *Client, repo string) (string, error) {
	installationID, err := a.installationForRepo(ctx, c, repo)
	if err != nil {
		return "", err
	}
	return a.tokenForInstallation(ctx, c, installationID)
}

func (a *AppAuth) installationForRepo(ctx context.Context, c *Client, repo string) (int64, error) {
	parts := strings.Split(strings.TrimSpace(repo), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return 0, fmt.Errorf("github: invalid repository %q", repo)
	}
	key := strings.ToLower(parts[0] + "/" + parts[1])

	a.mu.Lock()
	installationID, ok := a.installations[key]
	a.mu.Unlock()
	if ok && installationID > 0 {
		return installationID, nil
	}

	jwt, err := a.jwt(c.now())
	if err != nil {
		return 0, err
	}
	endpoint := c.baseURL + "/repos/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]) + "/installation"
	var payload struct {
		ID int64 `json:"id"`
	}
	if err := c.apiRequest(ctx, http.MethodGet, endpoint, jwt, nil, &payload); err != nil {
		var httpErr *HTTPError
		if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
			return 0, fmt.Errorf("%w on %s: %w", ErrAppNotInstalled, repo, err)
		}
		return 0, fmt.Errorf("github: get GitHub App installation for %s: %w", repo, err)
	}
	if payload.ID <= 0 {
		return 0, fmt.Errorf("github: GitHub App installation for %s has no id", repo)
	}

	a.mu.Lock()
	a.installations[key] = payload.ID
	a.mu.Unlock()
	return payload.ID, nil
}

func (a *AppAuth) installURL(ctx context.Context, c *Client) (string, error) {
	a.mu.Lock()
	slug := a.slug
	a.mu.Unlock()
	if slug == "" {
		jwt, err := a.jwt(c.now())
		if err != nil {
			return "", err
		}
		endpoint := c.baseURL + "/app"
		var payload struct {
			Slug string `json:"slug"`
		}
		if err := c.apiRequest(ctx, http.MethodGet, endpoint, jwt, nil, &payload); err != nil {
			return "", fmt.Errorf("github: get GitHub App info: %w", err)
		}
		slug = strings.TrimSpace(payload.Slug)
		if slug == "" {
			return "", errors.New("github: GitHub App response has no slug")
		}
		a.mu.Lock()
		a.slug = slug
		a.mu.Unlock()
	}
	return "https://github.com/apps/" + url.PathEscape(slug) + "/installations/new", nil
}

func (a *AppAuth) tokenForInstallation(ctx context.Context, c *Client, installationID int64) (string, error) {
	now := c.now()
	a.mu.Lock()
	cached := a.tokens[installationID]
	a.mu.Unlock()
	if cached.token != "" && cached.expiresAt.After(now.Add(appTokenRefreshMargin)) {
		return cached.token, nil
	}

	jwt, err := a.jwt(now)
	if err != nil {
		return "", err
	}
	endpoint := c.baseURL + "/app/installations/" + strconv.FormatInt(installationID, 10) + "/access_tokens"
	var payload struct {
		Token     string `json:"token"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := c.apiRequest(ctx, http.MethodPost, endpoint, jwt, []byte("{}"), &payload); err != nil {
		return "", fmt.Errorf("github: create GitHub App installation token: %w", err)
	}
	token := strings.TrimSpace(payload.Token)
	if token == "" {
		return "", errors.New("github: GitHub App installation token response has no token")
	}

	expiresAt := now.Add(50 * time.Minute)
	if value := strings.TrimSpace(payload.ExpiresAt); value != "" {
		if parsed, err := time.Parse(time.RFC3339, value); err == nil {
			expiresAt = parsed
		}
	}
	a.mu.Lock()
	a.tokens[installationID] = installationToken{token: token, expiresAt: expiresAt}
	a.mu.Unlock()
	return token, nil
}
