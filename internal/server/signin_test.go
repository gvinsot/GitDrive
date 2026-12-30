package server

import (
	"cmp"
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
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/secret"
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
			return cloud.OAuthClient{ID: "id", Secret: secret, Tenant: cmp.Or(e.tenant, "common")}, nil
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
	b := openPublic(e, "s", "Moi@example.org", "kim@example.org")
	contains(t, b.get("/", 200), "Continuer avec Google", "Continuer avec Microsoft")
	if res, err := b.http.Get(b.url); err != nil || res.Body.Close() != nil || res.Header.Get("Strict-Transport-Security") == "" {
		t.Errorf("HTTPS is not required: %v", err)
	}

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

	// The last one starts with the Kelvin sign, a "k" when folding case.
	for _, other := range []string{"autre@example.org", "\u212aim@example.org"} {
		contains(t, b.get(start(b, "google", other), 403), "pas autorisé")
	}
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
		connect := "/accounts/connect?space=atlas&in=/&provider=" + provider
		start := func(address string) url.Values {
			u := b.leave(address)
			if got := u.Query().Get("redirect_uri"); u.Host != "login.example" || got != b.url+"/oauth/callback" {
				t.Errorf("%s redirects to %s", u.Host, got)
			}
			if got := u.Query().Get("scope"); got != consentScope[provider] {
				t.Errorf("scope %q", got)
			}
			return u.Query()
		}
		q := start(connect)
		b.get("/oauth/callback?code=code&state=faux", 400)
		contains(t, b.get("/oauth/callback?error=access_denied&state="+q.Get("state"), 400), "annulée ou refusée", "<main inert", "Continuer avec")
		contains(t, b.get("/oauth/callback?code=code&state="+q.Get("state"), 200), "Compte connecté", "Racine", "<main inert")
		alias := strings.ReplaceAll(provider, "_", "-")
		id := func(alias string) string {
			a, err := e.store.Account(t.Context(), alias)
			if err != nil {
				return ""
			}
			return a.ID
		}
		first := id(alias)

		// Connecting the same account again renews it.
		q = start(connect)
		if !strings.Contains(q.Get("prompt"), "select_account") {
			t.Errorf("no choice of account: %s", q.Get("prompt"))
		}
		b.get("/oauth/callback?code=code&state="+q.Get("state"), 200)
		if renewed, second := id(alias) != first, id(alias+"-2") != ""; !renewed || second {
			t.Errorf("renewed: %v, second: %v", renewed, second)
		}
		// Folders mounted from an account never move to another one.
		q = start("/accounts/connect?provider=" + provider + "&alias=" + alias)
		before := id(alias)
		if err := e.store.SaveAccount(t.Context(), &control.Account{Alias: alias, ID: before, Provider: provider, Identity: "autre@example.org", Sealed: []byte("x")}, before); err != nil {
			t.Fatal(err)
		}
		refusal := map[string]string{"google": "alors que autre@example.org est attendu", "microsoft": "Impossible de vérifier"}[name]
		contains(t, b.get("/oauth/callback?code=code&state="+q.Get("state"), 400), refusal, "Reconnecter")
		if id(alias) != before {
			t.Error("the account was replaced")
		}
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

// The owner of a OneDrive is described by a name that anybody can take: only the
// identifier of the drive tells accounts apart.
func TestConsoleReconnectLookalike(t *testing.T) {
	f := newFakeCloud(t)
	f.nodes["root"] = &node{id: "root", name: "Racine", folder: true}
	e := setup(t)
	b := openPublic(e, "s", "moi@example.org")
	b.login(e)
	// consent connects the account that has this drive and this name.
	consent := func(want int, drive, name, query string) string {
		t.Helper()
		f.do(func() { f.drive, f.name = drive, name })
		q := b.leave("/accounts/connect?provider=onedrive" + query).Query()
		return b.get("/oauth/callback?code=code&state="+url.QueryEscape(q.Get("state")), want)
	}
	// id changes each time the account of an alias is connected.
	id := func(alias string) string {
		a, err := e.store.Account(t.Context(), alias)
		if err != nil {
			return ""
		}
		return a.ID
	}
	consent(200, "d1", "Moi", "")
	b.post("/spaces/atlas/new-drive", 200, "in", "", "account", "onedrive", "folder", "f", "name", "Drive", "mcp", "excerpts")

	const again = "&alias=onedrive"
	for _, name := range []string{"Moi", "moi@example.org"} {
		before := id("onedrive")
		consent(200, "d1", name, again) // The owner may have changed their name.
		renewed := id("onedrive")
		if renewed == before {
			t.Errorf("%s: not renewed", name)
		}
		contains(t, consent(400, "d2", name, again), "porte le même nom", "rien n'a changé", "Reconnecter")
		contains(t, consent(400, "d2", "Autre", again), "compte choisi est Autre, alors que "+name)
		page := consent(200, "d2", name, "&space=atlas") // Welcome under its own alias.
		contains(t, page, name+" (onedrive)", name+" (onedrive-2)")
		if id("onedrive") != renewed || id("onedrive-2") == "" {
			t.Errorf("%s: the alias moved to another account", name)
		}
		b.post("/accounts/onedrive-2/remove", 200)
	}

	// Earlier versions did not store the drive.
	box, err := secret.Load(e.srv.cfg.KeyFile)
	if err != nil {
		t.Fatal(err)
	}
	earlier := func(refreshToken string) string {
		a := &control.Account{Alias: "onedrive", ID: control.NewAccountID(), Provider: manifest.ProviderOneDrive, Identity: "Moi"}
		raw, _ := json.Marshal(args{"ClientID": "id", "ClientSecret": "s", "Tenant": "common", "RefreshToken": refreshToken})
		a.Sealed = box.Seal(raw, a.ID)
		if err := e.store.SaveAccount(t.Context(), a, id("onedrive")); err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	// While its authorization works, the provider tells which one it is.
	before := earlier("former")
	contains(t, consent(400, "d2", "Moi", again), "porte le même nom")
	if id("onedrive") != before {
		t.Error("the alias moved to another account")
	}
	consent(200, "d1", "Moi", again)
	// Then, the owner must decide.
	before = earlier("expired")
	contains(t, consent(400, "d1", "Moi", again), "Impossible de vérifier", "le retirer")
	if id("onedrive") != before {
		t.Error("replaced without being recognized")
	}
	b.post("/accounts/onedrive/remove", 200)
	contains(t, consent(200, "d1", "Moi", again+"&space=atlas&open=/Drive"), "Compte reconnecté", "note.txt")

	// Even so, a mounted folder never shows the drive of another account.
	b.post("/accounts/onedrive/remove", 200)
	page := consent(404, "d2", "Moi", again+"&space=atlas&open=/Drive")
	contains(t, page, "n'existe plus")
	lacks(t, page, "note.txt")
}

// A personal account is only a guest of the organization of the application,
// which has no drive for it: VDrive asks again where the account belongs.
func TestConsolePersonalAccountInOrganization(t *testing.T) {
	f := newFakeCloud(t)
	f.nodes["root"] = &node{id: "root", name: "Racine", folder: true}
	e := setup(t)
	e.tenant = organization
	b := openPublic(e, "s", "moi@example.org")
	b.login(e)
	const connect = "/accounts/connect?provider=onedrive&space=atlas&in=/"
	account := func() string {
		a, err := e.store.Account(t.Context(), "onedrive")
		if err != nil {
			return ""
		}
		return a.ID
	}

	// Without proof that the account is a personal one, only the owner can tell.
	f.do(func() { f.guest, f.idToken = true, idToken(args{"tid": organization}) })
	q := b.leave(connect).Query()
	contains(t, b.get("/oauth/callback?code=code&state="+q.Get("state"), 400), "GITDRIVE_MICROSOFT_TENANT", "« common »", "HTTP 401 accessDenied")

	f.do(func() { f.idToken = idToken(args{"tid": organization, "idp": "live.com"}) })
	for _, address := range []string{connect, connect + "&alias=onedrive"} {
		before := account()
		first := b.leave(address)
		if first.Path != "/"+organization {
			t.Errorf("first request to %s", first.Path)
		}
		next := b.leave("/oauth/callback?code=code&state=" + first.Query().Get("state"))
		q := next.Query()
		if next.Path != "/consumers" || q.Get("redirect_uri") != b.url+"/oauth/callback" || q.Get("scope") != consentScope[manifest.ProviderOneDrive] ||
			q.Get("code_challenge") == first.Query().Get("code_challenge") {
			t.Errorf("second request %s", next)
		}
		if account() != before {
			t.Error("connected as a guest")
		}
		contains(t, b.get("/oauth/callback?code=code&state="+first.Query().Get("state"), 400), "ne correspond pas") // Used once.
		// The folders are read with a refreshed token, from the right tenant.
		contains(t, b.get("/oauth/callback?code=code&state="+q.Get("state"), 200), "Compte connecté", "Racine", "<main inert")
		if account() == before {
			t.Error("not connected")
		}
	}

	// When the owner copies addresses, they get a second one.
	b = openConsole(e)
	b.login(e)
	copied := func(page string) string {
		t.Helper()
		u, err := url.Parse(extractOne(t, page, `(https://login[^"]+)`))
		if err != nil {
			t.Fatal(err)
		}
		return u.Query().Get("redirect_uri") + "?code=code&state=" + u.Query().Get("state")
	}
	page := b.post("/accounts/finish", 400, "address", copied(b.get(connect, 200)))
	contains(t, page, "Ce compte Microsoft est personnel", "https://login.example/consumers?")
	contains(t, b.post("/accounts/finish", 200, "address", copied(page)), "Compte connecté", "Racine")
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
