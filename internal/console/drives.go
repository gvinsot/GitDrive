package console

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/index"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/workspace"
)

// A drive is added in a modal, above the folder it is added to:
//
//	menu → (provider's consent) → newDrive → mountDrive
//	                                  ↕
//	                   newDriveExcept ↔ driveOptions
//
// Without script, each step is a page that draws the same folder behind the
// modal. The consent cannot be framed: the browser leaves for the provider,
// then comes back to the modal thanks to the target kept in the session.

// modal is drawn above a page, which it makes inert.
type modal struct {
	View, Title, Icon string
	Close             string // Address of the page without the modal.
	Data              any
}

// target is what an account is being connected for.
type target struct {
	Space, In string // Folder a drive is being added to.
	Open      string // Mounted folder to come back to instead.
	Item      string // Folder of the drive mounted at In, for other modals.
	// The owner only administers the accounts. The folder, if any, is the one
	// that the left column stays open on.
	Accounts bool
}

func targetOf(r *request) target {
	if r.FormValue("from") == "accounts" || r.FormValue("space") == "" {
		return accountsOf(r)
	}
	return target{Space: r.FormValue("space"), In: r.FormValue("in"), Open: r.FormValue("open")}
}

// over draws a modal above the folder of its target, or above the accounts.
func (c *console) over(r *request, to target, m *modal) (*result, error) {
	var res *result
	var err error
	if to.Accounts {
		m.Close = accountsLink(to)
		res, err = c.accountsPage(r.Context(), to)
	} else {
		in := strings.TrimSuffix("/"+strings.Trim(to.In, "/"), "/")
		m.Close = filesLink(to.Space, in, "item", to.Item)
		res, err = c.folderAt(r, to, in)
	}
	if err != nil {
		return nil, err
	}
	res.modal, res.title = m, m.Title
	return res, nil
}

func isDrive(provider string) bool {
	return provider == manifest.ProviderGoogleDrive || provider == manifest.ProviderOneDrive
}

// connectLink leads to the consent of a provider. It must be the address of a
// link: the content security policy forbids forms to end up on another site.
func connectLink(to target, provider, alias string) string {
	query := []string{"provider", provider, "alias", alias, "open", to.Open}
	if to.Accounts {
		query = append(query, "from", "accounts")
	}
	return link([]string{"accounts", "connect"}, append(query, to.query()...)...)
}

func pickLink(to target, alias string, query ...string) string {
	return link([]string{"spaces", to.Space, "new-drive"}, append([]string{"account", alias, "in", to.In}, query...)...)
}

// driveLink is where the menu of a folder adds a drive. Without any account, it
// starts by connecting one.
type driveLink struct{ Provider, URL string }

func (c *console) driveLinks(ctx context.Context, ws, in string) ([]driveLink, error) {
	accounts, err := c.Store.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	to := target{Space: ws, In: in}
	out := []driveLink{{manifest.ProviderGoogleDrive, ""}, {manifest.ProviderOneDrive, ""}}
	for i := range out {
		out[i].URL = connectLink(to, out[i].Provider, "")
		for _, a := range accounts {
			if a.Provider == out[i].Provider {
				out[i].URL = link([]string{"spaces", ws, "new-drive"}, "provider", a.Provider, "in", in)
			}
		}
	}
	return out, nil
}

// tab leads to an account of the provider.
type tab struct {
	Label, Alias, URL string
	Current           bool
}

func tabs(to target, accounts []*control.Account, current string) []tab {
	names := map[string]int{}
	for _, a := range accounts {
		names[a.Identity]++
	}
	var out []tab
	for _, a := range accounts {
		name := a.Identity
		if names[name] > 1 { // Different accounts may show the same name.
			name += " (" + a.Alias + ")"
		}
		out = append(out, tab{name, a.Alias, pickLink(to, a.Alias), a.Alias == current})
	}
	return out
}

// askAccount proposes to connect an account, or the one having this alias
// again.
func (c *console) askAccount(r *request, to target, provider, alias, problem string, others []tab) (*result, error) {
	title := "Connecter " + label(provider)
	if alias != "" {
		title = "Reconnecter " + label(provider)
	}
	_, unconfigured := c.OAuthClient(provider)
	res, err := c.over(r, to, &modal{View: "connect", Title: title, Icon: provider, Data: map[string]any{
		"Provider": provider, "Alias": alias, "Connect": connectLink(to, provider, alias), "Other": connectLink(to, provider, ""),
		"Space": to.Space, "Remove": to.Open,
		"Tabs": others, "Configured": unconfigured == nil}})
	if err != nil {
		return nil, err
	}
	res.problem = problem
	if problem == "" && unconfigured != nil {
		res.problem = unconfigured.Error()
	}
	return res, nil
}

// connectAccount leaves for the provider, or explains how to when the provider
// cannot come back to this console.
func (c *console) connectAccount(r *request) (*result, error) {
	provider, alias, to := r.FormValue("provider"), r.FormValue("alias"), targetOf(r)
	if !isDrive(provider) {
		return nil, userError{"Fournisseur inconnu."}
	}
	app, err := c.OAuthClient(provider)
	if err != nil {
		return c.askAccount(r, to, provider, alias, err.Error(), nil)
	}
	callback := ""
	if c.public(r.Request) && app.Secret != "" {
		callback = c.callback()
	}
	_, same, err := c.account(r.Context(), provider, "")
	if err != nil {
		return nil, err
	}
	z, err := cloud.Authorize(provider, alias, app, callback, alias == "" && len(same) > 0)
	if err != nil {
		return nil, userError{err.Error()}
	}
	if z.Reserved, err = c.mountedAliases(r.Context()); err != nil {
		return nil, err
	}
	c.mu.Lock()
	r.session.pending, r.session.target = z, to
	c.mu.Unlock()
	if callback != "" {
		return &result{redirect: z.URL}, nil
	}
	return c.askAddress(r, to, z)
}

// mountedAliases lists the accounts named by the manifests of all workspaces,
// approved or not.
func (c *console) mountedAliases(ctx context.Context) (out []string, err error) {
	names, err := c.Store.Workspaces(ctx)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		active, err := c.Store.Policy(ctx, name)
		if err != nil {
			return nil, err
		}
		roots := active.Roots()
		if _, head, err := c.Spaces.Committed(ctx, name); err == nil { // Else nothing more can be mounted there.
			roots = append(roots, head.Roots()...)
		}
		for _, rt := range roots {
			if rt.Remote() {
				out = append(out, rt.Mount().Account)
			}
		}
	}
	return out, nil
}

// askAddress asks for the address of the page the provider ends up on.
func (c *console) askAddress(r *request, to target, z *cloud.Authorization) (*result, error) {
	return c.over(r, to, &modal{View: "address", Title: "Connecter " + label(z.Provider), Icon: z.Provider, Data: z})
}

func (c *console) finishAccount(r *request) (*result, error) {
	return c.finish(r, r.PostFormValue("address"))
}

// finish connects the pending account. address holds the answer of the provider.
func (c *console) finish(r *request, address string) (*result, error) {
	c.mu.Lock()
	z, to := r.session.pending, r.session.target
	c.mu.Unlock()
	if z == nil {
		return nil, userError{"Aucune connexion de compte en cours, recommencer."}
	}
	accounts, err := c.Accounts(r.Context(), true)
	var acc *control.Account
	if err == nil {
		acc, err = accounts.Finish(r.Context(), z, address)
	}
	published := c.PublicURL != nil && z.Redirect == c.callback()
	var personal *cloud.PersonalAccountError
	if errors.As(err, &personal) {
		c.mu.Lock()
		r.session.pending = personal.Next
		c.mu.Unlock()
		c.Logger.Info("console account asked again as a personal one", "provider", z.Provider)
		if published {
			return &result{redirect: personal.Next.URL}, nil
		}
		z = personal.Next
	}
	if err != nil {
		problem, other := refused(err)
		if other != nil {
			_, problem = c.explain(r.Pattern, other)
		}
		var res *result
		if published {
			res, err = c.askAccount(r, to, z.Provider, z.Alias, problem, nil)
		} else {
			res, err = c.askAddress(r, to, z)
		}
		if err != nil {
			return nil, err
		}
		res.problem, res.status = problem, http.StatusBadRequest
		return res, nil
	}
	c.mu.Lock()
	r.session.pending, r.session.target = nil, target{}
	c.mu.Unlock()
	c.Logger.Info("console account connected", "provider", z.Provider)
	c.done(r, control.Event{Action: control.ActionConnectAccount, Detail: acc.Title()})
	switch {
	case to.Accounts:
		return &result{redirect: accountsLink(to), notice: "Compte connecté. Aucun fichier n'est exposé tant qu'un dossier n'est pas ajouté à un espace."}, nil
	case to.Open != "":
		return &result{redirect: filesLink(to.Space, to.Open), notice: "Compte reconnecté."}, nil
	}
	return &result{redirect: pickLink(to, acc.Alias), notice: "Compte connecté. Il reste à choisir le dossier à ajouter."}, nil
}

// account returns the account having an alias, or else the first one of a
// provider: nil if there is none. same lists those of the same provider.
func (c *console) account(ctx context.Context, provider, alias string) (acc *control.Account, same []*control.Account, err error) {
	if alias != "" {
		if acc, err = c.Store.Account(ctx, alias); err != nil {
			return nil, nil, err
		}
		provider = acc.Provider
	}
	all, err := c.Store.Accounts(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, a := range all {
		if a.Provider == provider {
			same = append(same, a)
		}
	}
	if acc == nil && len(same) > 0 {
		acc = same[0]
	}
	return acc, same, nil
}

// picked is the folder of a drive that a request is about.
type picked struct {
	to      target
	account *control.Account
	tabs    []tab
	conn    cloud.Connector
	here    cloud.Item
	name    string          // Proposed for here in the workspace.
	share   *manifest.Share // Rights on the whole workspace, if readable.
	write   bool            // The account may change files.
}

// pick finds the folder of a drive a request is about. If it cannot be read, it
// returns the page to show instead.
func (c *console) pick(r *request) (*picked, *result, error) {
	ctx, to := r.Context(), target{Space: r.PathValue("ws"), In: r.FormValue("in")}
	provider, alias := r.FormValue("provider"), r.FormValue("account")
	if alias == "" && !isDrive(provider) {
		return nil, nil, userError{"Fournisseur inconnu."}
	}
	acc, same, err := c.account(ctx, provider, alias)
	if err != nil {
		return nil, nil, err
	}
	if acc == nil {
		res, err := c.askAccount(r, to, provider, "", "", nil)
		return nil, res, err
	}
	p := &picked{to: to, account: acc, tabs: tabs(to, same, acc.Alias), share: c.spaceShare(ctx, to.Space), write: c.canWrite(ctx, acc.Provider, acc.Alias)}
	if _, p.conn, err = c.connector(ctx, acc.Alias, ""); err == nil {
		p.here, err = p.conn.Get(ctx, cmp.Or(r.FormValue("folder"), "root"))
	}
	if err == nil && !p.here.Folder {
		err = userError{"Cet élément n'est pas un dossier."}
	}
	if err != nil {
		res, err := c.unreadable(r, p, err)
		return nil, res, err
	}
	if p.name = cleanName(p.here.Name); p.whole() {
		p.name = cmp.Or(strings.TrimSpace(r.FormValue("whole")), c.wholeName(ctx, p))
	}
	return p, nil, nil
}

// whole reports whether the folder is the root of its drive.
func (p *picked) whole() bool { return p.here.ParentID == "" }

// wholeName proposes a name for a whole drive, whose own name means nothing in
// the workspace. Several drives of a provider get different ones.
func (c *console) wholeName(ctx context.Context, p *picked) string {
	name := label(p.account.Provider)
	sp, err := c.Spaces.Open(ctx, p.to.Space)
	if err != nil {
		return name
	}
	taken, err := sp.List(ctx, p.to.In)
	if err != nil { // Adding the drive will tell why.
		return name
	}
	for n := 2; slices.ContainsFunc(taken, func(e workspace.Entry) bool { return strings.EqualFold(e.Name, name) }); n++ {
		name = fmt.Sprintf("%s %d", label(p.account.Provider), n)
	}
	return name
}

// unreadable explains in the modal why a drive cannot be read.
func (c *console) unreadable(r *request, p *picked, cause error) (*result, error) {
	status, message := c.explain(r.Pattern, cause)
	if errors.Is(cause, cloud.ErrRevoked) {
		res, err := c.askAccount(r, p.to, p.account.Provider, p.account.Alias, revoked, p.tabs)
		if err == nil {
			res.status = status
		}
		return res, err
	}
	res, err := c.over(r, p.to, &modal{View: "unreadable", Title: addTitle(p.account.Provider), Icon: p.account.Provider,
		Data: map[string]any{"Tabs": p.tabs, "Retry": pickLink(p.to, p.account.Alias), "Connect": connectLink(p.to, p.account.Provider, ""), "Remove": ""}})
	if err != nil {
		return nil, err
	}
	res.problem, res.status = message, status
	return res, nil
}

const revoked = "L'autorisation de ce compte a expiré ou a été retirée."

func addTitle(provider string) string { return "Ajouter un dossier " + label(provider) }

// newDrive shows the folders of a drive, to add one of them in one click.
func (c *console) newDrive(r *request) (*result, error) {
	p, res, err := c.pick(r)
	if p == nil {
		return res, err
	}
	items, full, err := children(r.Context(), p.conn, p.here.ID)
	if err != nil {
		return c.unreadable(r, p, err)
	}
	m := p.rights(r)
	allow := ""
	if !p.write { // Connected when this right was optional.
		allow = connectLink(p.to, p.account.Provider, p.account.Alias)
	}
	return c.over(r, p.to, &modal{View: "pick", Title: addTitle(p.account.Provider), Icon: p.account.Provider, Data: map[string]any{
		"Space": p.to.Space, "In": p.to.In, "Account": p.account, "Tabs": p.tabs, "Connect": connectLink(p.to, p.account.Provider, ""),
		"Here": p.here, "HereName": hereName(p), "Name": p.name, "Whole": p.whole(), "Items": items, "Full": full, "MCP": m.MCP, "MCPModes": mcpModes, "Allow": allow}})
}

// hereName is the name shown for the folder of a drive. The one that OneDrive
// gives to its root is technical.
func hereName(p *picked) string {
	if p.whole() && p.here.Name == "root" {
		return label(p.account.Provider)
	}
	return p.here.Name
}

// back leads to the folder in the picker, with what was already chosen.
func (p *picked) back(name, mcp string) string {
	if !p.whole() {
		name = "" // The picker only asks for the name of a whole drive.
	}
	return pickLink(p.to, p.account.Alias, "folder", p.here.ID, "mcp", mcp, "whole", name)
}

// rights reads what assistants may do in a mount. By default, it has the rights
// of the whole workspace or, if they are unreadable, it is invisible.
func (p *picked) rights(r *request) manifest.Mount {
	share := manifest.Share{Index: manifest.IndexFulltext, MCP: manifest.MCPOff}
	if p.share != nil {
		share = *p.share
	}
	m := manifest.Mount{Index: cmp.Or(r.FormValue("index"), share.Index), MCP: cmp.Or(r.FormValue("mcp"), share.MCP)}
	write := r.FormValue("write") != ""
	if r.FormValue("index") == "" { // The first form does not ask for it.
		write = share.Write && m.MCP != manifest.MCPOff
	}
	m.Write = &write
	return m
}

// mount reads the settings of a mount.
func (p *picked) mount(ctx context.Context, r *request) (m manifest.Mount, name string, err error) {
	name = cmp.Or(strings.TrimSpace(r.FormValue("name")), p.name)
	m = p.rights(r)
	m.Path, m.Provider, m.Account = p.to.In+"/"+name, p.account.Provider, p.account.Alias
	m.FolderID, m.Exclude, m.ExcludeFolders = p.here.ID, patterns(r.FormValue("exclude")), excepted(r)
	if m.Provider == manifest.ProviderOneDrive {
		_, m.DriveID, err = p.conn.Identity(ctx)
	}
	return m, name, err
}

// driveOptions shows the settings of a mount and what it would include. It only
// reads.
func (c *console) driveOptions(r *request) (*result, error) {
	p, res, err := c.pick(r)
	if p == nil {
		return res, err
	}
	return c.optionsOf(r, p, "")
}

// optionsOf shows the form of a mount. The problem that prevented it, if any,
// replaces the preview.
func (c *console) optionsOf(r *request, p *picked, problem string) (*result, error) {
	m, name, err := p.mount(r.Context(), r)
	if err != nil {
		return c.unreadable(r, p, err)
	}
	data := struct {
		Space, In, Name, Exclude, Back string
		HereName                       string
		Except                         []folderBox
		Account                        *control.Account
		Here                           cloud.Item
		Mount                          manifest.Mount
		IndexModes, MCPModes           []option
		Write, Preview, Complete       bool
		Items                          []index.PreviewItem
		Included, Excluded             int
	}{Space: p.to.Space, In: p.to.In, Name: name, HereName: hereName(p), Exclude: strings.Join(m.Exclude, "\n"), Account: p.account, Here: p.here, Mount: m, Write: *m.Write,
		Back: p.back(name, m.MCP), IndexModes: indexModes, MCPModes: mcpModes}
	for _, f := range m.ExcludeFolders {
		data.Except = append(data.Except, tickedBox(f))
	}
	if problem == "" {
		var root manifest.Root
		if _, err = newPath(p.to.In, name); err == nil {
			root, err = manifest.MountRoot(m)
		}
		if err != nil {
			if problem, err = refused(err); err != nil {
				return nil, err
			}
		} else if data.Items, data.Complete, err = index.Preview(r.Context(), p.conn, root, maxPreview); err != nil {
			return c.unreadable(r, p, err)
		}
		data.Preview = problem == ""
		for i, it := range data.Items {
			if it.Excluded {
				data.Excluded++
			} else if !it.Folder {
				data.Included++
			}
			data.Items[i].Path = strings.TrimPrefix(it.Path, m.Path+"/")
		}
	}
	res, err := c.over(r, p.to, &modal{View: "options", Title: addTitle(p.account.Provider), Icon: p.account.Provider, Data: data})
	if err != nil {
		return nil, err
	}
	res.problem = problem
	return res, nil
}

// mountDrive adds the chosen folder to the workspace.
func (c *console) mountDrive(r *request) (*result, error) {
	if r.PostFormValue("folder") == "" {
		return nil, userError{"Choisir un dossier."}
	}
	p, res, err := c.pick(r)
	if p == nil {
		return res, err
	}
	m, name, err := p.mount(r.Context(), r)
	if err != nil {
		return c.unreadable(r, p, err)
	}
	ws := p.to.Space
	if m.Path, err = newPath(p.to.In, name); err == nil {
		err = c.Spaces.Free(r.Context(), ws, m.Path) // A mount must not hide existing files.
	}
	if s := p.share; s != nil && m.Index == s.Index && m.MCP == s.MCP && *m.Write == s.Write {
		m.Index, m.MCP, m.Write = "", "", nil // It follows the whole workspace, even if its rights change.
	}
	if err == nil {
		err = c.Spaces.AddMount(r.Context(), ws, m)
	}
	if err != nil {
		problem, err := refused(err)
		if err != nil {
			return nil, err
		}
		return c.optionsOf(r, p, problem)
	}
	c.done(r, control.Event{Action: control.ActionAddMount, Path: m.Path, Detail: p.account.Title()})
	notice := "« " + path.Base(m.Path) + " » est ajouté en lecture seule. "
	if p.write {
		notice = "« " + path.Base(m.Path) + " » est ajouté. "
	}
	if m.MCP == manifest.MCPOff {
		notice += "Il est invisible pour les assistants."
	} else {
		notice += "Les assistants ne le verront qu'après votre approbation."
	}
	return &result{redirect: filesLink(ws, m.Path), notice: notice}, nil
}
