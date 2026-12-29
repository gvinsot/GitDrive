# Connecter Google Drive et OneDrive

GitDrive demande un accès **en lecture seule**. Chaque installation utilise ses propres applications OAuth :
elles sont à créer une fois, puis servent à tous vos comptes.

Google et Microsoft accordent la lecture de **tout le drive**. C'est GitDrive qui limite l'accès aux dossiers
montés : rien d'autre n'est enregistré ni téléchargé.

## 1. Créer les applications

### Google

Dans la [console Google Cloud](https://console.cloud.google.com/) :

1. Créer un projet et activer **Google Drive API**.
2. Configurer l'écran de consentement avec la portée `https://www.googleapis.com/auth/drive.readonly`.
   - Compte Workspace : choisir le type **Internal**.
   - Compte personnel : choisir **External**, puis publier l'application (**In production**). En statut
     « Testing », l'autorisation expire après 7 jours. L'application n'étant pas validée par Google, un
     avertissement s'affiche lors de la connexion.
3. Créer un identifiant OAuth :
   - console privée : type **Desktop app** ;
   - console publiée : type **Web application**, avec l'URI de redirection `https://drive.vinsot.fr/oauth/callback`
     (votre nom public). Y ajouter `http://127.0.0.1:53682/` pour garder la commande `account add`.
4. Reporter l'identifiant et le secret dans `.env` : `GITDRIVE_GOOGLE_CLIENT_ID` et `GITDRIVE_GOOGLE_CLIENT_SECRET`.

### Microsoft

Dans le [centre d'administration Entra](https://entra.microsoft.com/), **App registrations → New registration** :

1. Types de comptes : organisations et comptes personnels, selon vos besoins.
2. Ajouter la plateforme **Mobile and desktop applications** avec l'adresse de redirection `http://localhost`.
3. Dans **API permissions**, ajouter les permissions déléguées Microsoft Graph `Files.Read` et `offline_access`.
4. Reporter l'identifiant de l'application dans `GITDRIVE_MICROSOFT_CLIENT_ID`. Aucun secret n'est nécessaire pour une console privée.
   Si la console est publiée, ajouter la plateforme **Web** avec `https://drive.vinsot.fr/oauth/callback`, créer un secret dans
   **Certificates & secrets** et le reporter dans `GITDRIVE_MICROSOFT_CLIENT_SECRET`.
   Si l'application est réservée à une organisation, indiquer son identifiant dans `GITDRIVE_MICROSOFT_TENANT`.

Relancer ensuite `docker compose up -d`.

Les étapes 2 et 3 se font en trois clics dans la [console](CONSOLE.md#ajouter-un-dossier-dun-drive), sans éditer de fichier.
Ce qui suit décrit la ligne de commande.

## 2. Connecter un compte

L'alias (`perso`, `travail`…) désignera le compte dans les manifestes.

```sh
docker compose exec gitdrive gitdrive account add google perso
docker compose exec gitdrive gitdrive account add onedrive travail
```

La commande affiche une adresse à ouvrir dans un navigateur, sur n'importe quelle machine. Après l'accord, le
navigateur arrive sur une page inaccessible : copier son adresse et la coller dans le terminal.

La première connexion crée `secrets/gitdrive.key`, qui chiffre les autorisations. **La sauvegarder à part** : sans
elle, il faut reconnecter les comptes.

## 3. Choisir un dossier

```sh
docker compose exec gitdrive gitdrive account folders travail         # racine
docker compose exec gitdrive gitdrive account folders travail ID      # sous-dossiers
```

Reporter les identifiants dans `data/repos/ESPACE/.gitdrive.yaml` (`drive_id` pour OneDrive seulement) :

```yaml
mounts:
  - path: /Contrats
    provider: google_drive
    account: perso
    folder_id: 1AbC…
    index: fulltext
    mcp: excerpts
    exclude: ["/RH/**", "**/*.zip"]
  - path: /Ventes
    provider: onedrive
    account: travail
    drive_id: b!xyz…
    folder_id: 01DEF…
    index: fulltext
    mcp: excerpts
```

Commiter, puis activer avec `docker compose exec gitdrive gitdrive workspace approve ESPACE`.
Un compte ajouté après l'activation est pris en compte en deux minutes au plus.

## Suivre et dépanner

`describe_workspace` donne l'état de chaque dossier, et `docker compose logs gitdrive` le détail des erreurs.

| `reason` | Signification |
|---|---|
| `FIRST_READ_IN_PROGRESS` | Premier parcours du dossier en cours |
| `ACCOUNT_NOT_CONNECTED` | Aucun compte connecté sous cet alias, ou d'un autre fournisseur |
| `ACCESS_REVOKED` | Autorisation expirée ou retirée : « Reconnecter » dans la console, ou `account add` avec le même alias |
| `FOLDER_NOT_FOUND` | Dossier supprimé, inaccessible, ou identifiant erroné |
| `SOURCE_ERROR`, `ACCESS_NOT_VERIFIED` | Accès non vérifié depuis cinq minutes, nouvel essai automatique |

Un fichier peut aussi rester sans texte : `NO_TEXT_LAYER` (scan), `CONTENT_NOT_AVAILABLE` (téléchargement
interdit ou format sans contenu lisible), `TOO_LARGE`, `UNREADABLE_FILE` (endommagé ou chiffré),
`DOWNLOAD_FAILED` (nouvel essai sous six heures).

## Retirer un accès

`gitdrive account remove ALIAS` supprime l'autorisation enregistrée. Les textes indexés sont effacés dès la
vérification suivante, en deux minutes au plus. Retirer aussi l'application dans les paramètres de sécurité du
compte Google ou Microsoft. Aucun fichier distant n'est jamais modifié.
