package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/secret"
)

// box loads the key of the secrets. It is created with the first account, but
// never replaced afterwards: the existing secrets would become unreadable.
func (a *app) box(ctx context.Context) (*secret.Box, error) {
	b, err := secret.Load(a.keyFile)
	if !errors.Is(err, fs.ErrNotExist) {
		return b, err
	}
	accounts, err := a.store.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	if len(accounts) > 0 {
		return nil, fmt.Errorf("clé %s introuvable : la restaurer, ou retirer les comptes existants", a.keyFile)
	}
	if err := secret.Create(a.keyFile); err != nil {
		return nil, fmt.Errorf("création de la clé : %w", err)
	}
	fmt.Fprintf(a.out, "Clé de chiffrement créée : %s. La sauvegarder à part.\n\n", a.keyFile)
	return secret.Load(a.keyFile)
}

func (a *app) accountAdd(ctx context.Context, kind, alias string, in io.Reader) error {
	var provider string
	var client cloud.OAuthClient
	switch kind {
	case "google":
		provider = manifest.ProviderGoogleDrive
		client = cloud.OAuthClient{ID: os.Getenv("GITDRIVE_GOOGLE_CLIENT_ID"), Secret: os.Getenv("GITDRIVE_GOOGLE_CLIENT_SECRET")}
		if client.ID == "" || client.Secret == "" {
			return errors.New("définir GITDRIVE_GOOGLE_CLIENT_ID et GITDRIVE_GOOGLE_CLIENT_SECRET (voir docs/CONNECTEURS.md)")
		}
	case "onedrive":
		provider = manifest.ProviderOneDrive
		client = cloud.OAuthClient{ID: os.Getenv("GITDRIVE_MICROSOFT_CLIENT_ID"), Tenant: env("GITDRIVE_MICROSOFT_TENANT", "common")}
		if client.ID == "" {
			return errors.New("définir GITDRIVE_MICROSOFT_CLIENT_ID (voir docs/CONNECTEURS.md)")
		}
	default:
		return fmt.Errorf("fournisseur inconnu %q : google ou onedrive", kind)
	}
	box, err := a.box(ctx)
	if err != nil {
		return err
	}
	acc, err := cloud.NewAccounts(a.store, box).Connect(ctx, provider, alias, client, in, a.out)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.out, "\nCompte %s connecté (%s). Aucun fichier n'est exposé tant qu'un dossier n'est pas monté.\n"+
		"Lister ses dossiers : gitdrive account folders %s\n", acc.Alias, acc.Identity, acc.Alias)
	return nil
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
	box, err := a.box(ctx)
	if err != nil {
		return err
	}
	c, err := cloud.NewAccounts(a.store, box).Open(ctx, acc.Provider, alias, "")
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
