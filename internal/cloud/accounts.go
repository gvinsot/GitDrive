package cloud

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/secret"
)

// credentials is what is sealed for an account. The OAuth client is included:
// a refresh token only works with the client that obtained it.
type credentials struct {
	ClientID, ClientSecret, Tenant, RefreshToken string
	// Write tells that the owner consented to changes. It is false for accounts
	// connected when VDrive could limit its request to reads.
	Write bool
	// Drive is the unique identifier of the main drive of a OneDrive account,
	// empty if an earlier version connected it.
	Drive string
}

// OAuthClient is an application registered by the owner.
type OAuthClient struct{ ID, Secret, Tenant string }

// Endpoint returns the OAuth addresses of a provider. A variable for tests.
var Endpoint = func(provider, tenant string) oauth2.Endpoint {
	if provider == manifest.ProviderGoogleDrive {
		return oauth2.Endpoint{AuthURL: "https://accounts.google.com/o/oauth2/v2/auth",
			TokenURL: "https://oauth2.googleapis.com/token", AuthStyle: oauth2.AuthStyleInParams}
	}
	base := "https://login.microsoftonline.com/" + url.PathEscape(tenant) + "/oauth2/v2.0/"
	return oauth2.Endpoint{AuthURL: base + "authorize", TokenURL: base + "token", AuthStyle: oauth2.AuthStyleInParams}
}

// driveScopes are always requested: they let the application read and change the
// whole drive. What VDrive really changes depends on the approved policies.
var driveScopes = map[string]string{
	manifest.ProviderGoogleDrive: "https://www.googleapis.com/auth/drive",
	manifest.ProviderOneDrive:    "Files.ReadWrite",
}

func config(provider string, c OAuthClient) *oauth2.Config {
	cfg := &oauth2.Config{ClientID: c.ID, ClientSecret: c.Secret, Endpoint: Endpoint(provider, c.Tenant), Scopes: []string{driveScopes[provider]}}
	if provider == manifest.ProviderGoogleDrive {
		cfg.RedirectURL = "http://127.0.0.1:53682/"
	} else {
		// openid tells where the account comes from, see personalGuest.
		cfg.Scopes = append(cfg.Scopes, "offline_access", "openid")
		cfg.RedirectURL = "http://localhost:53682/"
	}
	return cfg
}

// Accounts gives access to the connected accounts.
type Accounts struct {
	store *control.Store
	box   *secret.Box

	saving  sync.Mutex // Held from the choice of an alias to its use. Locked before mu.
	mu      sync.Mutex
	sources map[string]*source // By account ID.
}

// source is an account in use.
type source struct {
	oauth2.TokenSource
	write bool
	lock  chan struct{} // Held during a change.
}

// NewAccounts creates an Accounts.
func NewAccounts(store *control.Store, box *secret.Box) *Accounts {
	return &Accounts{store: store, box: box, sources: map[string]*source{}}
}

func httpContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Timeout: 30 * time.Second})
}

// LoadAccounts loads the key of the secrets. If create is set, a missing key is
// created and reported, but only while no account exists: the secrets of
// existing accounts would become unreadable.
func LoadAccounts(ctx context.Context, store *control.Store, keyFile string, create bool) (a *Accounts, created bool, err error) {
	box, err := secret.Load(keyFile)
	if errors.Is(err, fs.ErrNotExist) {
		existing, lerr := store.Accounts(ctx)
		if lerr != nil {
			return nil, false, lerr
		}
		if !create || len(existing) > 0 {
			return nil, false, fmt.Errorf("clé %s introuvable : la restaurer, ou retirer les comptes existants", keyFile)
		}
		if err := secret.Create(keyFile); err != nil {
			return nil, false, fmt.Errorf("création de la clé : %w", err)
		}
		created = true
		box, err = secret.Load(keyFile)
	}
	if err != nil {
		return nil, false, err
	}
	return NewAccounts(store, box), created, nil
}

// Authorization is a consent requested from the owner. As VDrive may run on
// a remote machine, the browser cannot reach it: the owner gives back the
// address of the page, starting with Redirect, on which the browser ends up.
type Authorization struct {
	// Alias is empty if Finish must choose it. If it already designates an
	// account, Finish refuses any other.
	Provider, Alias, URL, Redirect string
	// Reserved are aliases that a new account must not get, even if they are
	// free: folders are still mounted from the accounts that had them.
	Reserved []string

	app             OAuthClient
	cfg             *oauth2.Config
	state, verifier string
}

// PersonalAccountError means that the owner chose a personal Microsoft account
// while the application is set to use an organization. The account is only a
// guest there: its OneDrive is out of reach. Next asks for the same consent
// where personal accounts belong.
type PersonalAccountError struct{ Next *Authorization }

func (*PersonalAccountError) Error() string {
	return "ce compte Microsoft est personnel : l'autoriser une seconde fois, hors de l'organisation désignée par GITDRIVE_MICROSOFT_TENANT"
}

// Authorize prepares the connection of an account. callback is the address of
// the console that receives the answer. If empty, the owner copies the address
// of an unreachable local page. choose makes the provider ask which account to
// use, even if the browser is signed in to a single one.
func Authorize(provider, alias string, app OAuthClient, callback string, choose bool) (*Authorization, error) {
	if alias != "" && !manifest.ValidAlias(alias) {
		return nil, fmt.Errorf("alias de compte invalide %q (minuscules, chiffres, - et _)", alias)
	}
	if callback == "" && provider == manifest.ProviderOneDrive {
		app.Secret = "" // Microsoft refuses it for the address of a desktop application.
	}
	z := &Authorization{Provider: provider, Alias: alias, app: app, cfg: config(provider, app)}
	if callback != "" {
		z.cfg.RedirectURL = callback
	}
	prompt := "select_account"
	if provider == manifest.ProviderGoogleDrive {
		prompt = "consent" // Without it, Google gives no refresh token the second time.
		if choose {
			prompt = "select_account consent"
		}
	}
	z.request(oauth2.SetAuthURLParam("prompt", prompt))
	return z, nil
}

// request sets the address to open, with new secrets.
func (z *Authorization) request(opts ...oauth2.AuthCodeOption) {
	z.state, z.verifier = oauth2.GenerateVerifier(), oauth2.GenerateVerifier()
	z.URL = z.cfg.AuthCodeURL(z.state, append(opts, oauth2.S256ChallengeOption(z.verifier), oauth2.AccessTypeOffline)...)
	z.Redirect = z.cfg.RedirectURL
}

// personal returns the same request for a personal Microsoft account. The owner
// has just signed in with it, so nothing makes them choose it again.
func (z *Authorization) personal() *Authorization {
	next, cfg := *z, *z.cfg
	next.app.Tenant = consumers
	cfg.Endpoint = Endpoint(z.Provider, consumers)
	next.cfg = &cfg
	next.request()
	return &next
}

// Finish stores the account authorized by the owner. After a
// PersonalAccountError, the owner must be sent to its Next address.
func (a *Accounts) Finish(ctx context.Context, z *Authorization, address string) (*control.Account, error) {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil {
		return nil, errors.New("adresse invalide")
	}
	q := u.Query()
	if q.Get("state") != z.state {
		return nil, errors.New("cette adresse ne correspond pas à la demande en cours, recommencer")
	}
	switch e := q.Get("error"); e {
	case "":
	case "access_denied":
		return nil, errors.New("l'autorisation a été annulée ou refusée")
	default:
		return nil, fmt.Errorf("autorisation refusée : %s", e)
	}
	tok, err := z.cfg.Exchange(httpContext(ctx), q.Get("code"), oauth2.VerifierOption(z.verifier))
	if err != nil {
		var r *oauth2.RetrieveError
		if errors.As(err, &r) {
			return nil, fmt.Errorf("échange du code refusé : %s %s", r.ErrorCode, r.ErrorDescription)
		}
		return nil, err
	}
	if tok.RefreshToken == "" {
		return nil, errors.New("aucun jeton d'actualisation reçu")
	}
	// The owner may refuse a part of what is requested.
	if granted, _ := tok.Extra("scope").(string); granted != "" &&
		!slices.ContainsFunc(strings.Fields(granted), func(s string) bool {
			return strings.HasSuffix(strings.ToLower(s), strings.ToLower(driveScopes[z.Provider]))
		}) {
		return nil, errors.New("le fournisseur n'a pas accordé la lecture et l'écriture du drive : recommencer en acceptant tout ce qui est demandé")
	}
	c, err := Open(z.Provider, oauth2.StaticTokenSource(tok), "")
	if err != nil {
		return nil, err
	}
	owner, drive, err := c.Identity(ctx)
	if err != nil {
		var refused *apiError
		if z.Provider == manifest.ProviderOneDrive && oneOrganization(z.app.Tenant) && errors.As(err, &refused) && refused.status < 500 {
			if id, _ := tok.Extra("id_token").(string); personalGuest(id) {
				return nil, &PersonalAccountError{Next: z.personal()}
			}
			return nil, fmt.Errorf("compte autorisé, mais il n'a pas de OneDrive lisible dans l'organisation désignée par GITDRIVE_MICROSOFT_TENANT. "+
				"S'il vient d'ailleurs, donner à ce réglage la valeur « common » : %w", err)
		}
		return nil, fmt.Errorf("compte autorisé, mais son drive est illisible (API activée ? accès accordé ?) : %w", err)
	}
	unique := uniqueID(z.Provider, owner, drive)
	if unique == "" { // Two such accounts could not be told apart.
		return nil, errors.New("le fournisseur n'a pas donné l'identifiant de ce compte, recommencer")
	}
	a.saving.Lock()
	defer a.saving.Unlock()
	alias, previous, err := a.alias(ctx, z, owner, unique)
	if err != nil {
		return nil, err
	}
	acc := &control.Account{Alias: alias, ID: control.NewAccountID(), Provider: z.Provider, Identity: owner}
	acc.Sealed = a.seal(acc.ID, credentials{z.app.ID, z.app.Secret, z.app.Tenant, tok.RefreshToken, true, drive})
	if err := a.store.SaveAccount(ctx, acc, previous); errors.Is(err, control.ErrAccountChanged) {
		// The console and the command line are different processes.
		return nil, errors.New("un autre compte vient d'être connecté sous cet alias, recommencer")
	} else if err != nil {
		return nil, err
	}
	return acc, nil
}

// uniqueID returns what tells an account from any other one of its provider: the
// address of a Google account, or the drive of a OneDrive account. The owner of
// a OneDrive is only described by a name that anybody can take, or by an
// address that the administrator of an organization can choose.
func uniqueID(provider, owner, drive string) string {
	if provider == manifest.ProviderOneDrive {
		return drive
	}
	return owner
}

// known returns the uniqueID of a connected account. It is empty if nothing
// tells it: an earlier version did not store the drive, and the authorization
// that would give it no longer works.
func (a *Accounts) known(ctx context.Context, acc *control.Account) string {
	if acc.Provider != manifest.ProviderOneDrive {
		return uniqueID(acc.Provider, acc.Identity, "")
	}
	var c credentials
	raw, err := a.box.Open(acc.Sealed, acc.ID)
	if err != nil || json.Unmarshal(raw, &c) != nil {
		return ""
	}
	if c.Drive != "" {
		return c.Drive
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := a.Open(ctx, acc.Provider, acc.Alias, "")
	if err != nil {
		return ""
	}
	_, drive, err := conn.Identity(ctx)
	if err != nil {
		return ""
	}
	return drive
}

// alias returns the alias of an account that was just authorized, and the ID of
// the account it renews, if any. If the owner did not choose it, an account that
// is already connected keeps its own. Others are named after their provider:
// aliases are written in manifests and logs, where an address has no place.
func (a *Accounts) alias(ctx context.Context, z *Authorization, owner, unique string) (alias, previous string, err error) {
	accounts, err := a.store.Accounts(ctx)
	if err != nil {
		return "", "", err
	}
	taken := map[string]bool{}
	for _, k := range accounts {
		taken[k.Alias] = true
		switch {
		case z.Alias == "" && k.Provider == z.Provider:
			if a.known(ctx, k) == unique {
				return k.Alias, k.ID, nil
			}
		case k.Alias == z.Alias:
			return k.Alias, k.ID, a.checkSame(ctx, k, z.Provider, owner, unique)
		}
	}
	if z.Alias != "" {
		return z.Alias, "", nil
	}
	base := strings.ReplaceAll(z.Provider, "_", "-")
	alias = base
	for n := 2; taken[alias] || slices.Contains(z.Reserved, alias); n++ {
		alias = fmt.Sprintf("%s-%d", base, n)
	}
	return alias, "", nil
}

// checkSame refuses to give the alias of an account to another one, or to one
// that cannot be told from it. The names shown to the owner prove nothing.
func (a *Accounts) checkSame(ctx context.Context, old *control.Account, provider, owner, unique string) error {
	expected := ""
	if old.Provider == provider {
		if expected = a.known(ctx, old); expected == unique {
			return nil
		}
	}
	switch {
	case old.Provider == provider && expected == "":
		return errors.New("impossible de vérifier qu'il s'agit du même compte, car il a été connecté par une version antérieure : rien n'a changé. " +
			"Pour le remplacer, le retirer, puis le connecter de nouveau avec le même alias ou en ouvrant un de ses dossiers")
	case old.Identity == owner:
		return fmt.Errorf("le compte choisi porte le même nom que celui attendu ici, %s, mais c'est un autre compte : rien n'a changé", owner)
	}
	return fmt.Errorf("le compte choisi est %s, alors que %s est attendu ici : rien n'a changé", owner, old.Identity)
}

// Connect asks the owner to authorize an account from a terminal.
func (a *Accounts) Connect(ctx context.Context, provider, alias string, app OAuthClient, in io.Reader, out io.Writer) (*control.Account, error) {
	z, err := Authorize(provider, alias, app, "", false)
	if err != nil {
		return nil, err
	}
	lines := bufio.NewReader(in)
	for {
		acc, err := a.ask(ctx, z, lines, out)
		var personal *PersonalAccountError
		if !errors.As(err, &personal) {
			return acc, err
		}
		message := err.Error()
		fmt.Fprintf(out, "\n%s%s.\n\n", strings.ToUpper(message[:1]), message[1:])
		z = personal.Next // Of the tenant of personal accounts, so this happens once.
	}
}

// ask shows a request in a terminal and reads the answer.
func (a *Accounts) ask(ctx context.Context, z *Authorization, in *bufio.Reader, out io.Writer) (*control.Account, error) {
	fmt.Fprintf(out, `1. Ouvrir cette adresse dans un navigateur et autoriser l'accès en lecture et en écriture :

%s

2. Le navigateur affiche ensuite une page inaccessible, dont l'adresse commence par
   %s : c'est normal. Copier cette adresse complète et la coller ici :
`, z.URL, z.Redirect)
	line, err := in.ReadString('\n')
	if err != nil && (line == "" || !errors.Is(err, io.EOF)) {
		return nil, fmt.Errorf("lecture de l'adresse : %w", err)
	}
	return a.Finish(ctx, z, line)
}

func (a *Accounts) seal(id string, c credentials) []byte {
	raw, _ := json.Marshal(c)
	return a.box.Seal(raw, id)
}

// Open returns a connector on a drive of an account. It returns
// control.ErrNotFound if the account is not connected.
func (a *Accounts) Open(ctx context.Context, provider, alias, driveID string) (Connector, error) {
	src, err := a.source(ctx, provider, alias)
	if err != nil {
		return nil, err
	}
	return Open(provider, src, driveID)
}

// CanWrite reports whether the owner let VDrive change the drive of an
// account.
func (a *Accounts) CanWrite(ctx context.Context, provider, alias string) (bool, error) {
	src, err := a.source(ctx, provider, alias)
	return err == nil && src.write, err
}

// Volume opens the folder of a mount for changes. It returns ErrReadOnly if
// the account was only connected for reading.
func (a *Accounts) Volume(ctx context.Context, m *manifest.Mount) (*Volume, error) {
	v, write, err := a.volume(ctx, m)
	if err == nil && !write {
		return nil, ErrReadOnly
	}
	return v, err
}

// Source opens the folder of a mount to copy from it, for which an account only
// connected for reading is enough.
func (a *Accounts) Source(ctx context.Context, m *manifest.Mount) (*Volume, error) {
	v, _, err := a.volume(ctx, m)
	return v, err
}

func (a *Accounts) volume(ctx context.Context, m *manifest.Mount) (v *Volume, write bool, err error) {
	src, err := a.source(ctx, m.Provider, m.Account)
	if err != nil {
		return nil, false, err
	}
	w, err := openWriter(m.Provider, src, m.DriveID)
	if err != nil {
		return nil, false, err
	}
	return &Volume{w: w, mount: m, lock: src.lock}, src.write, nil
}

func (a *Accounts) source(ctx context.Context, provider, alias string) (*source, error) {
	acc, err := a.store.Account(ctx, alias)
	if err != nil {
		return nil, err
	}
	if acc.Provider != provider {
		return nil, fmt.Errorf("account %q belongs to %s: %w", alias, acc.Provider, control.ErrNotFound)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	src := a.sources[acc.ID]
	if src == nil {
		raw, err := a.box.Open(acc.Sealed, acc.ID)
		if err != nil {
			return nil, err
		}
		var c credentials
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, err
		}
		src = &source{write: c.Write, lock: make(chan struct{}, 1),
			TokenSource: oauth2.ReuseTokenSource(nil, &rotating{accounts: a, id: acc.ID, cred: c,
				cfg: config(provider, OAuthClient{c.ClientID, c.ClientSecret, c.Tenant})})}
		a.sources[acc.ID] = src
	}
	return src, nil
}

// rotating refreshes tokens and saves the refresh token when it changes, as
// Microsoft does on every use. ReuseTokenSource serializes the calls.
type rotating struct {
	accounts *Accounts
	id       string
	cfg      *oauth2.Config
	cred     credentials
}

func (r *rotating) Token() (*oauth2.Token, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	tok, err := r.cfg.TokenSource(httpContext(ctx), &oauth2.Token{RefreshToken: r.cred.RefreshToken}).Token()
	if err != nil {
		return nil, err
	}
	if tok.RefreshToken != "" && tok.RefreshToken != r.cred.RefreshToken {
		r.cred.RefreshToken = tok.RefreshToken
		if err := r.accounts.store.UpdateSecret(ctx, r.id, r.accounts.seal(r.id, r.cred)); err != nil {
			return nil, err
		}
	}
	return tok, nil
}
