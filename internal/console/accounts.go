package console

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/index"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

const (
	maxPreview = 500
	maxBrowse  = 2000
)

var errBrowseFull = errors.New("listing limit reached")

// target is the folder an account is being connected or browsed for. It is
// empty when the owner only administers the accounts.
type target struct{ Space, Path string }

func targetOf(r *request) target { return target{r.FormValue("space"), r.FormValue("path")} }

func (c *console) accounts(r *request) (*result, error) {
	accounts, err := c.Store.Accounts(r.Context())
	if err != nil {
		return nil, err
	}
	return &result{page: "accounts", title: "Comptes", data: map[string]any{"Accounts": accounts}}, nil
}

func (c *console) newAccount(r *request) (*result, error) {
	provider := r.FormValue("provider")
	if provider != manifest.ProviderOneDrive {
		provider = manifest.ProviderGoogleDrive
	}
	res := &result{page: "new-account", title: "Connecter un compte", data: map[string]any{"Provider": provider, "Target": targetOf(r)}}
	if _, err := c.OAuthClient(provider); err != nil {
		res.problem = err.Error()
	}
	return res, nil
}

func (c *console) connectAccount(r *request) (*result, error) {
	provider := r.PostFormValue("provider")
	if provider != manifest.ProviderGoogleDrive && provider != manifest.ProviderOneDrive {
		return nil, userError{"Fournisseur inconnu."}
	}
	app, err := c.OAuthClient(provider)
	if err != nil {
		return nil, userError{err.Error()}
	}
	callback := ""
	if c.public(r.Request) && app.Secret != "" {
		callback = c.callback()
	}
	z, err := cloud.Authorize(provider, strings.TrimSpace(r.PostFormValue("alias")), app, callback)
	if err != nil {
		return nil, userError{err.Error()}
	}
	existing, err := c.Store.Account(r.Context(), z.Alias)
	if err != nil && !errors.Is(err, control.ErrNotFound) {
		return nil, err
	}
	c.mu.Lock()
	r.session.pending, r.session.target = z, targetOf(r)
	c.mu.Unlock()
	return &result{page: "authorize", title: "Connecter un compte", data: map[string]any{"Request": z, "Existing": existing, "Automatic": callback != ""}}, nil
}

func (c *console) finishAccount(r *request) (*result, error) {
	return c.finish(r, r.PostFormValue("address"))
}

// finish connects the pending account. address holds the answer of the provider.
func (c *console) finish(r *request, address string) (*result, error) {
	c.mu.Lock()
	z := r.session.pending
	c.mu.Unlock()
	if z == nil {
		return nil, userError{"Aucune connexion de compte en cours, recommencer."}
	}
	accounts, err := c.Accounts(r.Context(), true)
	if err != nil {
		return nil, userError{err.Error()}
	}
	acc, err := accounts.Finish(r.Context(), z, address)
	if err != nil {
		return nil, userError{err.Error()}
	}
	c.mu.Lock()
	to := r.session.target
	r.session.pending, r.session.target = nil, target{}
	c.mu.Unlock()
	return &result{redirect: link([]string{"accounts", acc.Alias}, "space", to.Space, "path", to.Path),
		notice: "Compte connecté. Aucun fichier n'est exposé tant qu'un dossier n'est pas monté. Sauvegarder à part la clé de chiffrement."}, nil
}

func (c *console) removeAccount(r *request) (*result, error) {
	if err := c.Store.RemoveAccount(r.Context(), r.PathValue("alias")); err != nil {
		return nil, err
	}
	return &result{redirect: "/accounts", notice: "Compte retiré. Ses textes indexés seront effacés à la prochaine vérification."}, nil
}

func (c *console) connector(ctx context.Context, alias string) (*control.Account, cloud.Connector, error) {
	acc, err := c.Store.Account(ctx, alias)
	if err != nil {
		return nil, nil, err
	}
	accounts, err := c.Accounts(ctx, false)
	if err != nil {
		return nil, nil, userError{err.Error()}
	}
	conn, err := accounts.Open(ctx, acc.Provider, alias, "")
	return acc, conn, err
}

// children lists a folder, sub-folders first. full is true if the limit was
// reached.
func children(ctx context.Context, conn cloud.Connector, folder string) (items []cloud.Item, full bool, err error) {
	err = conn.Children(ctx, folder, func(page []cloud.Item) error {
		for _, it := range page {
			if it.Removed {
				continue
			}
			if len(items) == maxBrowse {
				return errBrowseFull
			}
			items = append(items, it)
		}
		return nil
	})
	full = errors.Is(err, errBrowseFull)
	if err != nil && !full {
		return nil, false, err
	}
	slices.SortFunc(items, func(a, b cloud.Item) int {
		if a.Folder != b.Folder {
			if a.Folder {
				return -1
			}
			return 1
		}
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.ID, b.ID))
	})
	return items, full, nil
}

// browse shows one folder of an account, to choose what to mount.
func (c *console) browse(r *request) (*result, error) {
	acc, conn, err := c.connector(r.Context(), r.PathValue("alias"))
	if err != nil {
		return nil, err
	}
	here, err := conn.Get(r.Context(), cmp.Or(r.FormValue("folder"), "root"))
	if err != nil {
		return nil, err
	}
	if !here.Folder {
		return nil, userError{"Cet élément n'est pas un dossier."}
	}
	items, full, err := children(r.Context(), conn, here.ID)
	if err != nil {
		return nil, err
	}
	return &result{page: "browse", title: "Choisir un dossier", data: map[string]any{"Account": acc, "Here": here,
		"Items": items, "Full": full, "Target": targetOf(r)}}, nil
}

// mountForm prepares a mount and shows what it would include. It only reads.
func (c *console) mountForm(r *request) (*result, error) {
	ctx := r.Context()
	acc, conn, err := c.connector(ctx, r.PathValue("alias"))
	if err != nil {
		return nil, err
	}
	here, err := conn.Get(ctx, r.FormValue("folder_id"))
	if err != nil {
		return nil, err
	}
	if !here.Folder {
		return nil, userError{"Cet élément n'est pas un dossier."}
	}
	m := mountFromForm(r)
	m.Provider, m.Account, m.FolderID = acc.Provider, acc.Alias, here.ID
	m.Path = cmp.Or(m.Path, "/"+strings.NewReplacer("/", "_", `\`, "_").Replace(here.Name))
	// By default, a new mount is invisible to assistants.
	m.Index, m.MCP = cmp.Or(m.Index, manifest.IndexFulltext), cmp.Or(m.MCP, manifest.MCPOff)
	if acc.Provider == manifest.ProviderOneDrive {
		if _, m.DriveID, err = conn.Identity(ctx); err != nil {
			return nil, err
		}
	}
	spaces, err := c.Store.Workspaces(ctx)
	if err != nil {
		return nil, err
	}
	data := struct {
		Account              *control.Account
		Mount                manifest.Mount
		Name, Exclude, Space string
		Spaces               []string
		IndexModes, MCPModes []option
		Problem              string
		Items                []index.PreviewItem
		Complete             bool
		Included, Excluded   int
	}{Account: acc, Mount: m, Name: here.Name, Exclude: strings.Join(m.Exclude, "\n"), Space: r.FormValue("space"),
		Spaces: spaces, IndexModes: indexModes, MCPModes: mcpModes}
	root, err := manifest.MountRoot(m)
	if err != nil {
		data.Problem = err.Error()
		return &result{page: "mount", title: "Monter un dossier", data: data}, nil
	}
	if data.Items, data.Complete, err = index.Preview(ctx, conn, root, maxPreview); err != nil {
		return nil, err
	}
	for _, it := range data.Items {
		if it.Excluded {
			data.Excluded++
		} else if !it.Folder {
			data.Included++
		}
	}
	return &result{page: "mount", title: "Monter un dossier", data: data}, nil
}
