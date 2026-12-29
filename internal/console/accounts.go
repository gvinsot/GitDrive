package console

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/control"
)

const (
	maxPreview = 500
	maxBrowse  = 2000
)

var errBrowseFull = errors.New("listing limit reached")

func (c *console) accounts(r *request) (*result, error) {
	accounts, err := c.Store.Accounts(r.Context())
	if err != nil {
		return nil, err
	}
	type line struct {
		*control.Account
		Write          bool
		Connect, Allow string // Allow also asks for changes.
	}
	var lines []line
	for _, a := range accounts {
		lines = append(lines, line{a, c.canWrite(r.Context(), a.Provider, a.Alias), connectLink(target{}, a.Provider, a.Alias), writeLink(target{}, a.Provider, a.Alias)})
	}
	return &result{page: "accounts", title: "Comptes", data: map[string]any{"Accounts": lines}}, nil
}

func (c *console) removeAccount(r *request) (*result, error) {
	if err := c.Store.RemoveAccount(r.Context(), r.PathValue("alias")); err != nil {
		return nil, err
	}
	return &result{redirect: "/accounts", notice: "Compte retiré. Ses textes indexés seront effacés à la prochaine vérification."}, nil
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
