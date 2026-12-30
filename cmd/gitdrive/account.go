package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

// oauthClient returns the application registered by the owner.
func oauthClient(provider string) (cloud.OAuthClient, error) {
	if provider == manifest.ProviderGoogleDrive {
		c := cloud.OAuthClient{ID: os.Getenv("GITDRIVE_GOOGLE_CLIENT_ID"), Secret: os.Getenv("GITDRIVE_GOOGLE_CLIENT_SECRET")}
		if c.ID == "" || c.Secret == "" {
			return c, errors.New("définir GITDRIVE_GOOGLE_CLIENT_ID et GITDRIVE_GOOGLE_CLIENT_SECRET (voir docs/CONNECTEURS.md)")
		}
		return c, nil
	}
	c := cloud.OAuthClient{ID: os.Getenv("GITDRIVE_MICROSOFT_CLIENT_ID"), Secret: os.Getenv("GITDRIVE_MICROSOFT_CLIENT_SECRET"),
		Tenant: env("GITDRIVE_MICROSOFT_TENANT", "common")}
	if c.ID == "" {
		return c, errors.New("définir GITDRIVE_MICROSOFT_CLIENT_ID (voir docs/CONNECTEURS.md)")
	}
	return c, nil
}

func (a *app) accountAdd(ctx context.Context, kind, alias string, in io.Reader) error {
	provider := map[string]string{"google": manifest.ProviderGoogleDrive, "onedrive": manifest.ProviderOneDrive}[kind]
	if provider == "" {
		return fmt.Errorf("fournisseur inconnu %q : google ou onedrive", kind)
	}
	client, err := oauthClient(provider)
	if err != nil {
		return err
	}
	accounts, created, err := cloud.LoadAccounts(ctx, a.store, a.keyFile, true)
	if err != nil {
		return err
	}
	if created {
		fmt.Fprintf(a.out, "Clé de chiffrement créée : %s. La sauvegarder à part.\n\n", a.keyFile)
	}
	acc, err := accounts.Connect(ctx, provider, alias, client, in, a.out)
	if err != nil {
		return err
	}
	a.done(ctx, control.Event{Action: control.ActionConnectAccount, Detail: acc.Title()})
	fmt.Fprintf(a.out, "\nCompte %s connecté (%s). Aucun fichier n'est exposé tant qu'un dossier n'est pas monté.\n"+
		"Lister ses dossiers : gitdrive account folders %s\n", acc.Alias, acc.Identity, acc.Alias)
	return nil
}

func (a *app) accountRemove(ctx context.Context, alias string) error {
	acc, err := a.store.Account(ctx, alias)
	if err == nil {
		err = a.store.RemoveAccount(ctx, alias)
	}
	if err == nil {
		a.done(ctx, control.Event{Action: control.ActionRemoveAccount, Detail: acc.Title()})
	}
	return err
}

func (a *app) accountList(ctx context.Context) error {
	accounts, err := a.store.Accounts(ctx)
	if err != nil {
		return err
	}
	for _, c := range accounts {
		fmt.Fprintf(a.out, "%-20s %-13s %-30s %s\n", c.Alias, c.Provider, c.Identity, c.Created.Format(time.RFC3339))
	}
	return nil
}

func (a *app) accountFolders(ctx context.Context, alias, id string) error {
	acc, err := a.store.Account(ctx, alias)
	if err != nil {
		return err
	}
	accounts, _, err := cloud.LoadAccounts(ctx, a.store, a.keyFile, false)
	if err != nil {
		return err
	}
	c, err := accounts.Open(ctx, acc.Provider, alias, "")
	if err != nil {
		return err
	}
	if acc.Provider == manifest.ProviderOneDrive {
		_, drive, err := c.Identity(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(a.out, "drive_id: %s\n", drive)
	}
	return c.Children(ctx, id, func(items []cloud.Item) error {
		for _, it := range items {
			if it.Folder && !it.Removed {
				fmt.Fprintf(a.out, "folder_id: %-40s %q\n", it.ID, it.Name)
			}
		}
		return nil
	})
}
