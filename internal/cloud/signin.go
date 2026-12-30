package cloud

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/gvinsot/GitDrive/internal/manifest"
)

const (
	// consumerTenant is the tenant of personal Microsoft accounts (Hotmail, Outlook).
	consumerTenant = "9188040d-6c67-4c5b-b112-36a304b66dad"
	// consumers is the name of that tenant in the addresses of Microsoft.
	consumers = "consumers"
)

// oneOrganization reports whether a tenant designates a single organization.
func oneOrganization(tenant string) bool {
	switch strings.ToLower(tenant) {
	case "", "common", "organizations", consumers, consumerTenant:
		return false
	}
	return true
}

// idClaims are the useful claims of an ID token.
type idClaims struct {
	Iss, Aud, Nonce, Email, Tid string
	Idp                         string // Only set by Microsoft, for guests.
	Exp                         int64
	Verified                    bool `json:"email_verified"`
}

// decodeIDToken does not check the signature: the token must come straight from
// the provider over TLS (OpenID Connect Core, 3.1.3.7), never from a browser.
func decodeIDToken(token string) (c idClaims, err error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return c, errors.New("cloud: no usable ID token")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(raw, &c) != nil {
		return c, errors.New("cloud: malformed ID token")
	}
	return c, nil
}

// personalGuest reports whether an ID token was given by an organization to a
// personal Microsoft account. Microsoft documents both forms of the claim.
func personalGuest(token string) bool {
	c, err := decodeIDToken(token)
	return err == nil && c.Tid != consumerTenant && (c.Idp == "live.com" || strings.Contains(c.Idp, consumerTenant))
}

// ErrUnverified means that the provider does not vouch for the address.
var ErrUnverified = errors.New("cloud: the provider does not vouch for this address")

// SignIn is a request to identify a person. It gives no access to a drive. The
// exported fields must be kept by the browser that started it, and only there.
type SignIn struct {
	Provider               string
	State, Verifier, Nonce string
}

// NewSignIn starts an identification.
func NewSignIn(provider string) *SignIn {
	return &SignIn{Provider: provider, State: oauth2.GenerateVerifier(), Verifier: oauth2.GenerateVerifier(),
		Nonce: oauth2.GenerateVerifier()}
}

func (s *SignIn) config(app OAuthClient, callback string) *oauth2.Config {
	return &oauth2.Config{ClientID: app.ID, ClientSecret: app.Secret, Endpoint: Endpoint(s.Provider, app.Tenant),
		RedirectURL: callback, Scopes: []string{"openid", "email", "profile"}}
}

// URL is the page of the provider to open.
func (s *SignIn) URL(app OAuthClient, callback string) string {
	return s.config(app, callback).AuthCodeURL(s.State, oauth2.S256ChallengeOption(s.Verifier),
		oauth2.SetAuthURLParam("nonce", s.Nonce), oauth2.SetAuthURLParam("prompt", "select_account"))
}

// Finish exchanges the code and returns the verified address of the person.
// The caller has already compared the state.
func (s *SignIn) Finish(ctx context.Context, app OAuthClient, callback, code string) (string, error) {
	tok, err := s.config(app, callback).Exchange(httpContext(ctx), code, oauth2.VerifierOption(s.Verifier))
	if err != nil {
		var r *oauth2.RetrieveError
		if errors.As(err, &r) {
			return "", fmt.Errorf("cloud: sign-in code refused: %s", r.ErrorCode)
		}
		return "", err
	}
	raw, _ := tok.Extra("id_token").(string)
	return s.identity(raw, app, time.Now())
}

// identity checks the claims of an ID token received from the provider itself.
func (s *SignIn) identity(token string, app OAuthClient, now time.Time) (string, error) {
	c, err := decodeIDToken(token)
	if err != nil {
		return "", err
	}
	if c.Aud != app.ID || c.Nonce != s.Nonce || now.After(time.Unix(c.Exp, 0).Add(time.Minute)) {
		return "", errors.New("cloud: ID token rejected")
	}
	if s.Provider == manifest.ProviderGoogleDrive {
		if c.Iss != "https://accounts.google.com" && c.Iss != "accounts.google.com" {
			return "", errors.New("cloud: unexpected ID token issuer")
		}
		if !c.Verified || c.Email == "" {
			return "", ErrUnverified
		}
		return c.Email, nil
	}
	if c.Tid == "" || c.Iss != "https://login.microsoftonline.com/"+c.Tid+"/v2.0" {
		return "", errors.New("cloud: unexpected ID token issuer")
	}
	// The administrator of any organization can give any address to its users.
	// Only personal accounts, or the one organization chosen by the owner
	// (Microsoft then refuses the others), can be trusted.
	if !oneOrganization(app.Tenant) && c.Tid != consumerTenant {
		return "", ErrUnverified
	}
	if c.Email == "" {
		return "", ErrUnverified
	}
	return c.Email, nil
}
