package server

import (
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/console"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/workspace"
)

// openPublic returns a browser on the console published over HTTPS.
func openPublic(e *env, secret string, owners ...string) *browser {
	e.t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	public := &url.URL{Scheme: "https", Host: srv.Listener.Addr().String()}
	srv.Config.Handler = console.New(console.Config{Store: e.store, Service: e.srv.Service(), Accounts: e.srv.Accounts,
		Spaces: workspace.New(filepath.Dir(e.repo.Dir), e.store),
		OAuthClient: func(string) (cloud.OAuthClient, error) {
			return cloud.OAuthClient{ID: "id", Secret: secret, Tenant: "common"}, nil
		},
		PublicURL: public, Owners: owners, Logger: slog.New(slog.DiscardHandler)})
	srv.StartTLS()
	e.t.Cleanup(srv.Close)
	client := srv.Client()
	client.Jar, _ = cookiejar.New(nil)
	return &browser{e.t, srv.URL, client}
}

// leave follows a link to the provider and returns the address it leads to.
func (b *browser) leave(path string) *url.URL {
	b.t.Helper()
	c := *b.http
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := c.Get(b.url + path)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	for _, ck := range res.Cookies() {
		if !strings.HasPrefix(ck.Name, "__Host-") || !ck.Secure || !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode {
			b.t.Errorf("weak cookie %s", ck)
		}
	}
	u, err := res.Location()
	if err != nil {
		b.t.Fatal(res.Status, err)
	}
	return u
}

func TestConsoleSignIn(t *testing.T) {
	f := newFakeCloud(t)
	f.nodes["root"] = &node{id: "root", name: "Racine", folder: true}
	e := setup(t)
	b := openPublic(e, "s", "Moi@example.org")
	contains(t, b.get("/", 200), "Continuer avec Google", "Continuer avec Microsoft")

	// start opens the page of a provider, which then vouches for an address.
	start := func(b *browser, name, email string) string {
		u := b.leave("/login/" + name)
		q := u.Query()
		if u.Host != "login.example" || q.Get("redirect_uri") != b.url+"/oauth/callback" ||
			q.Get("code_challenge") == "" || strings.Contains(q.Get("scope"), "drive") {
			t.Fatalf("unexpected request %s", u)
		}
		const personal = "9188040d-6c67-4c5b-b112-36a304b66dad"
		claims := args{"aud": "id", "nonce": q.Get("nonce"), "email": email, "email_verified": true,
			"iss": "https://accounts.google.com", "exp": time.Now().Add(time.Hour).Unix()}
		if name == "microsoft" {
			claims["iss"], claims["tid"] = "https://login.microsoftonline.com/"+personal+"/v2.0", personal
		}
		raw, _ := json.Marshal(claims)
		f.do(func() { f.idToken = "e30." + base64.RawURLEncoding.EncodeToString(raw) + ".x" })
		return "/oauth/callback?code=code&state=" + url.QueryEscape(q.Get("state"))
	}

	contains(t, b.get(start(b, "google", "autre@example.org"), 403), "pas autorisé")
	contains(t, b.get("/", 200), "Continuer avec Google")
	// Only the browser that started a sign-in can finish it.
	stolen := start(b, "google", "moi@example.org")
	contains(t, openPublic(e, "s", "moi@example.org").get(stolen, 200), "Continuer avec Google")
	b.get("/oauth/callback?code=code&state=faux", 200)
	lacks(t, b.get("/", 200), "Espaces")
	b.get("/login/dropbox", 404)

	for _, name := range []string{"google", "microsoft"} {
		contains(t, b.get(start(b, name, "moi@example.org"), 200), "Espaces")
		contains(t, b.get("/", 200), "Espaces")

		// Accounts are connected without copying any address.
		provider := map[string]string{"google": manifest.ProviderGoogleDrive, "microsoft": manifest.ProviderOneDrive}[name]
		page := b.post("/accounts", 200, "provider", provider, "alias", name)
		lacks(t, page, "/accounts/finish")
		u, _ := url.Parse(extractOne(t, page, `(https://login[^"]+)`))
		if got := u.Query().Get("redirect_uri"); got != b.url+"/oauth/callback" {
			t.Errorf("redirect to %s", got)
		}
		b.get("/oauth/callback?code=code&state=faux", 400)
		contains(t, b.get("/oauth/callback?code=code&state="+u.Query().Get("state"), 200), "Compte connecté")
		b.post("/logout", 200)
		lacks(t, b.get("/", 200), "Espaces")
	}

	// A new console key also closes these sessions.
	b.get(start(b, "google", "moi@example.org"), 200)
	if _, err := e.store.NewConsoleKey(t.Context()); err != nil {
		t.Fatal(err)
	}
	contains(t, b.get("/", 200), "Continuer avec Google", "Clé d'accès")
}

func TestConsoleSignInNotConfigured(t *testing.T) {
	e := setup(t)
	for _, b := range []*browser{openPublic(e, "s"), openPublic(e, "", "moi@example.org")} {
		contains(t, b.get("/", 200), "pas encore configurée")
		b.get("/login/google", 404)
		b.login(e) // The key remains usable.
	}
	page := openPublic(e, "s").get("/", 200)
	contains(t, page, "GITDRIVE_OWNER_EMAILS")
	lacks(t, page, "CLIENT_ID", "CLIENT_SECRET")
	page = openPublic(e, "", "moi@example.org").get("/", 200)
	contains(t, page, "GITDRIVE_GOOGLE_CLIENT_SECRET", "GITDRIVE_MICROSOFT_CLIENT_SECRET")
	lacks(t, page, "CLIENT_ID", "OWNER_EMAILS", "moi@example.org")
	// Not offered at the private address, which providers cannot redirect to.
	lacks(t, openConsole(e).get("/", 200), "Google")
}
