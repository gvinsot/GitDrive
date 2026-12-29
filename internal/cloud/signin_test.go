package cloud

import (
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/gvinsot/GitDrive/internal/manifest"
)

func TestIdentity(t *testing.T) {
	const other = "11111111-2222-3333-4444-555555555555"
	ms := func(tid string) string { return "https://login.microsoftonline.com/" + tid + "/v2.0" }
	for name, tc := range map[string]struct {
		provider, tenant string
		change           map[string]any
		ok               bool
	}{
		"google":               {manifest.ProviderGoogleDrive, "", nil, true},
		"google unverified":    {manifest.ProviderGoogleDrive, "", map[string]any{"email_verified": false}, false},
		"other issuer":         {manifest.ProviderGoogleDrive, "", map[string]any{"iss": "https://evil.example"}, false},
		"other application":    {manifest.ProviderGoogleDrive, "", map[string]any{"aud": "x"}, false},
		"replayed":             {manifest.ProviderGoogleDrive, "", map[string]any{"nonce": "x"}, false},
		"expired":              {manifest.ProviderGoogleDrive, "", map[string]any{"exp": 1}, false},
		"hotmail":              {manifest.ProviderOneDrive, "common", map[string]any{"iss": ms(consumerTenant), "tid": consumerTenant}, true},
		"foreign organization": {manifest.ProviderOneDrive, "common", map[string]any{"iss": ms(other), "tid": other}, false},
		"own organization":     {manifest.ProviderOneDrive, other, map[string]any{"iss": ms(other), "tid": other}, true},
		"tenant mismatch":      {manifest.ProviderOneDrive, "common", map[string]any{"iss": ms(other), "tid": consumerTenant}, false},
		"no address":           {manifest.ProviderOneDrive, other, map[string]any{"iss": ms(other), "tid": other, "email": ""}, false},
	} {
		s := NewSignIn(tc.provider)
		claims := map[string]any{"iss": "https://accounts.google.com", "aud": "id", "nonce": s.Nonce,
			"email": "moi@example.org", "email_verified": true, "exp": time.Now().Add(time.Hour).Unix()}
		for k, v := range tc.change {
			claims[k] = v
		}
		raw, _ := json.Marshal(claims)
		email, err := s.identity("e30."+base64.RawURLEncoding.EncodeToString(raw)+".x", OAuthClient{ID: "id", Tenant: tc.tenant}, time.Now())
		if (err == nil) != tc.ok || tc.ok && email != "moi@example.org" {
			t.Errorf("%s: %q, %v", name, email, err)
		}
	}
	if _, err := NewSignIn(manifest.ProviderGoogleDrive).identity("", OAuthClient{}, time.Now()); err == nil {
		t.Error("empty token accepted")
	}
}
