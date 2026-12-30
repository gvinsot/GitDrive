package console

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

const (
	maxPreview = 500
	maxBrowse  = 2000
	// trailTime bounds what a drive may delay the page that repairs its account.
	trailTime = 5 * time.Second
)

var errBrowseFull = errors.New("listing limit reached")

// accountsOf reads the folder that the page of the accounts was opened from,
// none if it was from the choice of a workspace.
func accountsOf(r *request) target {
	in := strings.TrimSuffix("/"+strings.Trim(r.FormValue("in"), "/"), "/")
	return target{Accounts: true, Space: r.FormValue("space"), In: in, Item: r.FormValue("item")}
}

func (to target) query() []string { return []string{"space", to.Space, "in", to.In, "item", to.Item} }

// accountsLink is the page of the accounts, which keeps the left column open on
// the folder of its target.
func accountsLink(to target) string { return link([]string{"accounts"}, to.query()...) }

func (c *console) accounts(r *request) (*result, error) {
	return c.accountsPage(r.Context(), accountsOf(r))
}

func (c *console) accountsPage(ctx context.Context, to target) (*result, error) {
	accounts, err := c.Store.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	type line struct {
		*control.Account
		Write           bool
		Connect, Remove string
	}
	var lines []line
	for _, a := range accounts {
		lines = append(lines, line{a, c.canWrite(ctx, a.Provider, a.Alias), connectLink(to, a.Provider, a.Alias),
			link([]string{"accounts", a.Alias, "remove"}, to.query()...)})
	}
	connect := []driveLink{{manifest.ProviderGoogleDrive, ""}, {manifest.ProviderOneDrive, ""}}
	for i := range connect {
		connect[i].URL = connectLink(to, connect[i].Provider, "")
	}
	res := &result{page: "accounts", title: "Comptes", data: map[string]any{"Accounts": lines, "Connect": connect, "Space": to.Space}}
	if to.Space != "" {
		res.space, res.section, res.path, res.item = to.Space, "accounts", to.In, to.Item
		res.trail = c.trailTo(ctx, to)
	}
	return res, nil
}

// trailTo returns the folders of a drive down to the one of a target. There are
// none if it cannot be read: the accounts are where the owner repairs that.
func (c *console) trailTo(ctx context.Context, to target) []crumb {
	if to.Item == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, trailTime)
	defer cancel()
	sp, err := c.Spaces.Open(ctx, to.Space)
	if err != nil {
		return nil
	}
	root, ok := sp.Root(to.In)
	if !ok || !root.Remote() || root.Path != to.In {
		return nil
	}
	found := make(chan []crumb, 1)
	go func() { // Renewing a token does not stop with ctx.
		m := root.Mount()
		_, conn, err := c.connector(ctx, m.Account, m.DriveID)
		var trail []cloud.Item
		if err == nil {
			_, trail, _ = cloud.Trail(ctx, conn, m, to.Item)
		}
		found <- openFolders(to.Space, root.Path, trail)
	}()
	select {
	case trail := <-found:
		return trail
	case <-ctx.Done():
		return nil
	}
}

func (c *console) removeAccount(r *request) (*result, error) {
	acc, err := c.Store.Account(r.Context(), r.PathValue("alias"))
	if err == nil {
		err = c.Store.RemoveAccount(r.Context(), acc.Alias)
	}
	if err != nil {
		return nil, err
	}
	c.done(r, control.Event{Action: control.ActionRemoveAccount, Detail: acc.Title()})
	return &result{redirect: accountsLink(accountsOf(r)), notice: "Compte retiré. Ses textes indexés seront effacés à la prochaine vérification."}, nil
}

// connector opens a drive of an account, its main one if driveID is empty.
func (c *console) connector(ctx context.Context, alias, driveID string) (*control.Account, cloud.Connector, error) {
	acc, err := c.Store.Account(ctx, alias)
	if err != nil {
		return nil, nil, err
	}
	accounts, err := c.Accounts(ctx, false)
	if err != nil {
		return nil, nil, userError{err.Error()}
	}
	conn, err := accounts.Open(ctx, acc.Provider, alias, driveID)
	return acc, conn, err
}

// canWrite reports whether files can be changed with an account. Failures are
// reported by what reads the drive.
func (c *console) canWrite(ctx context.Context, provider, alias string) bool {
	accounts, err := c.Accounts(ctx, false)
	if err != nil {
		return false
	}
	ok, err := accounts.CanWrite(ctx, provider, alias)
	return err == nil && ok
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
