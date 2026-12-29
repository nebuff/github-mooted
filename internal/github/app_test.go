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
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func testAppKey(t *testing.T) (*rsa.PrivateKey, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	return key, pem.EncodeToMemory(block)
}

func verifyAppJWT(header, wantIssuer string, pub *rsa.PublicKey, now time.Time) error {
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return fmt.Errorf("Authorization = %q, want Bearer JWT", header)
	}
	raw := strings.TrimPrefix(header, prefix)
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return fmt.Errorf("JWT has %d parts, want 3", len(parts))
	}
	headerJSON, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return fmt.Errorf("decode JWT header: %w", err)
	}
	var hdr struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}
	if err := json.Unmarshal(headerJSON, &hdr); err != nil {
		return fmt.Errorf("parse JWT header: %w", err)
	}
	if hdr.Alg != "RS256" || hdr.Typ != "JWT" {
		return fmt.Errorf("JWT header = %+v, want RS256 JWT", hdr)
	}

	claimsJSON, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return fmt.Errorf("decode JWT claims: %w", err)
	}
	var claims struct {
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
		Iss string `json:"iss"`
	}
	if err := json.Unmarshal(claimsJSON, &claims); err != nil {
		return fmt.Errorf("parse JWT claims: %w", err)
	}
	if claims.Iss != wantIssuer {
		return fmt.Errorf("JWT iss = %q, want %q", claims.Iss, wantIssuer)
	}
	if claims.Iat > now.Unix() || claims.Iat < now.Add(-2*time.Minute).Unix() {
		return fmt.Errorf("JWT iat = %d, want near %d", claims.Iat, now.Unix())
	}
	if claims.Exp <= now.Unix() || claims.Exp > now.Add(10*time.Minute).Unix() {
		return fmt.Errorf("JWT exp = %d, want within 10 minutes of %d", claims.Exp, now.Unix())
	}

	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return fmt.Errorf("decode JWT signature: %w", err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], signature); err != nil {
		return fmt.Errorf("verify JWT signature: %w", err)
	}
	return nil
}

func TestFetchEventsWithGitHubApp(t *testing.T) {
	key, keyPEM := testAppKey(t)
	app, err := NewAppAuth(AppAuthOptions{ClientID: "Iv1.test", PrivateKeyPEM: keyPEM})
	if err != nil {
		t.Fatalf("NewAppAuth: %v", err)
	}

	var mu sync.Mutex
	now := time.Date(2030, 5, 6, 7, 8, 9, 0, time.UTC)
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	installationCalls, tokenCalls, eventsCalls := 0, 0, 0
	tokenVersion := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		currentNow := now
		switch strings.ToLower(r.URL.Path) {
		case "/repos/octocat/hello-world/installation":
			installationCalls++
			if r.Method != http.MethodGet {
				t.Errorf("installation method = %s, want GET", r.Method)
			}
			if err := verifyAppJWT(r.Header.Get("Authorization"), "Iv1.test", &key.PublicKey, currentNow); err != nil {
				t.Errorf("installation request JWT: %v", err)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id": 4242}`))

		case "/app/installations/4242/access_tokens":
			tokenCalls++
			tokenVersion++
			if r.Method != http.MethodPost {
				t.Errorf("token method = %s, want POST", r.Method)
			}
			if err := verifyAppJWT(r.Header.Get("Authorization"), "Iv1.test", &key.PublicKey, currentNow); err != nil {
				t.Errorf("token request JWT: %v", err)
			}
			if got := r.Header.Get("X-GitHub-Api-Version"); got != "2022-11-28" {
				t.Errorf("token request API version = %q", got)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      fmt.Sprintf("ghs_test_%d", tokenVersion),
				"expires_at": currentNow.Add(time.Hour).UTC().Format(time.RFC3339),
			})

		case "/repos/octocat/hello-world/events":
			eventsCalls++
			wantAuth := fmt.Sprintf("Bearer ghs_test_%d", tokenVersion)
			if got := r.Header.Get("Authorization"); got != wantAuth {
				t.Errorf("events Authorization = %q, want %q", got, wantAuth)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))

		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(Options{
		BaseURL:            srv.URL,
		App:                app,
		UserAgent:          "github-watch-test",
		MinRequestInterval: 0,
		Now:                nowFn,
	})
	ctx := context.Background()
	if err := client.CheckRepo(ctx, "octocat/Hello-World"); err != nil {
		t.Fatalf("CheckRepo: %v", err)
	}
	for i := 0; i < 2; i++ {
		page, err := client.FetchEvents(ctx, "octocat/Hello-World", "", 1)
		if err != nil {
			t.Fatalf("FetchEvents %d: %v", i+1, err)
		}
		if page.NotModified || len(page.Events) != 0 {
			t.Fatalf("page %d = %+v, want empty 200 page", i+1, page)
		}
	}

	// The installation and its token are cached across polls.
	mu.Lock()
	if installationCalls != 1 || tokenCalls != 1 || eventsCalls != 2 {
		t.Errorf("after 2 polls: installation=%d token=%d events=%d, want 1, 1, 2", installationCalls, tokenCalls, eventsCalls)
	}
	// Advance past the token refresh margin.
	now = now.Add(56 * time.Minute)
	mu.Unlock()

	if _, err := client.FetchEvents(ctx, "octocat/hello-world", "", 1); err != nil {
		t.Fatalf("FetchEvents after token refresh: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if installationCalls != 1 || tokenCalls != 2 || eventsCalls != 3 {
		t.Errorf("after refresh: installation=%d token=%d events=%d, want 1, 2, 3", installationCalls, tokenCalls, eventsCalls)
	}
}

func TestFetchEventsGitHubAppNotInstalled(t *testing.T) {
	key, keyPEM := testAppKey(t)
	app, err := NewAppAuth(AppAuthOptions{AppID: 12345, PrivateKeyPEM: keyPEM})
	if err != nil {
		t.Fatalf("NewAppAuth: %v", err)
	}
	now := time.Date(2030, 5, 6, 7, 8, 9, 0, time.UTC)
	eventsCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/octocat/Hello-World/installation":
			if err := verifyAppJWT(r.Header.Get("Authorization"), "12345", &key.PublicKey, now); err != nil {
				t.Errorf("installation request JWT: %v", err)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		case "/repos/octocat/Hello-World/events":
			eventsCalls++
			_, _ = w.Write([]byte(`[]`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(Options{
		BaseURL:            srv.URL,
		App:                app,
		UserAgent:          "github-watch-test",
		MinRequestInterval: 0,
		Now:                func() time.Time { return now },
	})
	_, err = client.FetchEvents(context.Background(), "octocat/Hello-World", "", 1)
	if err == nil {
		t.Fatal("FetchEvents succeeded for a repository without the app")
	}
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusNotFound {
		t.Fatalf("error = %v, want wrapped HTTP 404", err)
	}
	if !errors.Is(err, ErrAppNotInstalled) {
		t.Errorf("error = %v, want ErrAppNotInstalled", err)
	}
	if !strings.Contains(err.Error(), "not installed") {
		t.Errorf("error = %q, want it to say the app is not installed", err)
	}
	if eventsCalls != 0 {
		t.Errorf("eventsCalls = %d, want 0", eventsCalls)
	}
	if err := client.CheckRepo(context.Background(), "octocat/Hello-World"); !errors.Is(err, ErrAppNotInstalled) {
		t.Errorf("CheckRepo error = %v, want ErrAppNotInstalled", err)
	}
}

func TestGitHubAppInstallURL(t *testing.T) {
	key, keyPEM := testAppKey(t)
	app, err := NewAppAuth(AppAuthOptions{ClientID: "Iv1.test", PrivateKeyPEM: keyPEM})
	if err != nil {
		t.Fatalf("NewAppAuth: %v", err)
	}
	now := time.Date(2030, 5, 6, 7, 8, 9, 0, time.UTC)
	appCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/app" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		appCalls++
		if r.Method != http.MethodGet {
			t.Errorf("app method = %s, want GET", r.Method)
		}
		if err := verifyAppJWT(r.Header.Get("Authorization"), "Iv1.test", &key.PublicKey, now); err != nil {
			t.Errorf("app request JWT: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"slug":"mooted-github"}`))
	}))
	defer srv.Close()

	client := NewClient(Options{
		BaseURL:            srv.URL,
		App:                app,
		UserAgent:          "github-watch-test",
		MinRequestInterval: 0,
		Now:                func() time.Time { return now },
	})
	want := "https://github.com/apps/mooted-github/installations/new"
	for i := 0; i < 2; i++ {
		got, err := client.AppInstallURL(context.Background())
		if err != nil {
			t.Fatalf("AppInstallURL %d: %v", i+1, err)
		}
		if got != want {
			t.Errorf("AppInstallURL %d = %q, want %q", i+1, got, want)
		}
	}
	if appCalls != 1 {
		t.Errorf("appCalls = %d, want 1 cached call", appCalls)
	}

	plain := NewClient(Options{BaseURL: srv.URL, UserAgent: "github-watch-test", MinRequestInterval: 0})
	if got, err := plain.AppInstallURL(context.Background()); err != nil || got != "" {
		t.Errorf("AppInstallURL without app = %q, %v; want empty, nil", got, err)
	}
}

func TestFetchEventsGitHubAppTokenRateLimit(t *testing.T) {
	_, keyPEM := testAppKey(t)
	app, err := NewAppAuth(AppAuthOptions{ClientID: "Iv1.test", PrivateKeyPEM: keyPEM})
	if err != nil {
		t.Fatalf("NewAppAuth: %v", err)
	}
	now := time.Date(2030, 5, 6, 7, 8, 9, 0, time.UTC)
	reset := now.Add(3 * time.Minute)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/octocat/Hello-World/installation" {
			_, _ = w.Write([]byte(`{"id": 77}`))
			return
		}
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", fmt.Sprintf("%d", reset.Unix()))
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	}))
	defer srv.Close()

	client := NewClient(Options{
		BaseURL:            srv.URL,
		App:                app,
		UserAgent:          "github-watch-test",
		MinRequestInterval: 0,
		Now:                func() time.Time { return now },
	})
	_, err = client.FetchEvents(context.Background(), "octocat/Hello-World", "", 1)
	var rateErr *RateLimitError
	if !errors.As(err, &rateErr) || !rateErr.RateLimited || rateErr.StatusCode != http.StatusForbidden {
		t.Fatalf("error = %v, rate error = %+v, want rate limit", err, rateErr)
	}
	if !rateErr.ResetAt.Equal(reset) {
		t.Errorf("ResetAt = %s, want %s", rateErr.ResetAt, reset)
	}
}

func TestNewAppAuthRejectsInvalidPrivateKey(t *testing.T) {
	if _, err := NewAppAuth(AppAuthOptions{ClientID: "Iv1.test", PrivateKeyPEM: []byte("not a key")}); err == nil {
		t.Fatal("NewAppAuth succeeded with invalid PEM")
	}
	if _, err := NewAppAuth(AppAuthOptions{PrivateKeyPEM: []byte("not a key")}); err == nil {
		t.Fatal("NewAppAuth succeeded without an issuer")
	}
}
