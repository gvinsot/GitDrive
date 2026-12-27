# GitDrive

Serveur [MCP](https://modelcontextprotocol.io) auto-hébergé, livré en conteneur Docker, qui fait le pont entre
Google Drive, OneDrive et Git : les assistants lisent les dossiers que vous choisissez, et les livrables
approuvés sont conservés dans Git.

- [Spécifications](docs/SPECIFICATIONS.md)
- [Plan et avancement](docs/PLAN.md)

> **État : prototype (lot 1).** Seuls les fichiers des dépôts Git locaux sont servis, en lecture.
> Les connecteurs Google Drive et OneDrive, OAuth, la console web, les lots et les brouillons ne sont pas
> encore développés.

## Démarrer

```sh
mkdir -p data/db data/repos            # à créer avant Docker, sinon ils appartiennent à root
export GITDRIVE_UID=$(id -u) GITDRIVE_GID=$(id -g)
docker compose up -d --build
docker compose exec gitdrive gitdrive workspace init atlas
```

1. Ajouter des fichiers texte dans `data/repos/atlas/Documents/`.
2. Dans `data/repos/atlas/.gitdrive.yaml`, choisir ce qui est exposé, par exemple `mcp: excerpts`.
3. Commiter dans ce dépôt : seul le contenu commité est lu.
4. Activer la politique, puis créer un jeton :

```sh
docker compose exec gitdrive gitdrive workspace approve atlas
docker compose exec gitdrive gitdrive token create -workspace atlas -name claude-code
```

Un manifeste commité n'accorde aucun droit tant qu'il n'est pas approuvé. `gitdrive workspace show atlas`
affiche l'écart. `gitdrive token revoke ID` prend effet à la requête suivante.

## Connecter un client

```sh
claude mcp add --transport http gitdrive http://127.0.0.1:8080/mcp --header "Authorization: Bearer gd_…"
```

Un connecteur distant exige une URL HTTPS publique sur le port 443. Placer un proxy TLS devant GitDrive et ne
publier que `/mcp`. ChatGPT demandera OAuth, prévu au lot 1b.

| Outil | Portée | Rôle |
|---|---|---|
| `describe_workspace` | `catalog.read` | Racines, droits, fraîcheur, lacunes |
| `list_files` | `catalog.read` | Contenu d'un dossier |
| `search` | `catalog.read` (noms), `content.read` (texte) | Recherche classée avec extraits |
| `fetch` | `content.read` | Lecture bornée avec version et repère |

## Configuration

| Variable | Défaut (hors conteneur) | Rôle |
|---|---|---|
| `GITDRIVE_ADDR` | `127.0.0.1:8080` | Adresse d'écoute |
| `GITDRIVE_DB_DIR` | `data/db` | Jetons (empreintes), politiques et index : **données sensibles** |
| `GITDRIVE_REPOS_DIR` | `data/repos` | Un dépôt Git par espace |
| `GITDRIVE_SYNC_INTERVAL` | `5s` | Fréquence de détection des commits |
| `GITDRIVE_ALLOWED_ORIGINS` | vide | Origines de navigateur admises sur `/mcp` |

## Développer

Go 1.27 et Git suffisent, sans CGO.

```sh
go vet ./... && go test ./...
go run ./cmd/gitdrive serve
```
