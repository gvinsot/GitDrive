# Connecter Google Drive et OneDrive

VDrive demande toujours un accès **en lecture et en écriture**. Chaque installation utilise ses propres applications OAuth :
elles sont à créer une fois, puis servent à tous vos comptes.

Google et Microsoft accordent cet accès à **tout le drive**. C'est VDrive qui se limite aux dossiers montés : rien d'autre n'est
enregistré, téléchargé ni modifié. Connecter un compte ne laisse pas les assistants écrire, voir [Écriture](#écriture).

## 1. Créer les applications

### Google

Dans la [console Google Cloud](https://console.cloud.google.com/) :

1. Créer un projet et activer **Google Drive API**.
2. Configurer l'écran de consentement avec la portée `https://www.googleapis.com/auth/drive`.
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

1. Types de comptes : organisations et comptes personnels, selon vos besoins. Un OneDrive personnel (Hotmail, Outlook) exige un choix
   qui inclut les comptes personnels.
2. Ajouter la plateforme **Mobile and desktop applications** avec l'adresse de redirection `http://localhost`.
3. Dans **API permissions**, ajouter les permissions déléguées Microsoft Graph `Files.ReadWrite` et `offline_access`.
4. Reporter l'identifiant de l'application dans `GITDRIVE_MICROSOFT_CLIENT_ID`. Aucun secret n'est nécessaire pour une console privée.
   Si la console est publiée, ajouter la plateforme **Web** avec `https://drive.vinsot.fr/oauth/callback`, créer un secret dans
   **Certificates & secrets** et le reporter dans `GITDRIVE_MICROSOFT_CLIENT_SECRET`.
5. Laisser `GITDRIVE_MICROSOFT_TENANT` à `common`, sauf si l'application est réservée à une organisation, ou si les adresses de cette
   organisation doivent ouvrir la console : indiquer alors son identifiant.

Un compte personnel n'est qu'un invité dans une organisation, où il n'a pas de OneDrive : Microsoft répond `401 accessDenied`, quelles que
soient les permissions. Si `GITDRIVE_MICROSOFT_TENANT` désigne une organisation, VDrive le détecte et redemande l'accord hors d'elle : deux
passages chez Microsoft au lieu d'un. Pour le compte d'une **autre** organisation, il faut `common`.

Relancer ensuite `docker compose up -d`.

Les étapes 2 et 3 se font en trois clics dans la [console](CONSOLE.md#ajouter-un-dossier-dun-drive), sans éditer de fichier.
Ce qui suit décrit la ligne de commande.

## 2. Connecter un compte

L'alias (`perso`, `travail`…) désignera le compte dans les manifestes.

```sh
docker compose exec vdrive vdrive account add google perso
docker compose exec vdrive vdrive account add onedrive travail
```

La commande affiche une adresse à ouvrir dans un navigateur, sur n'importe quelle machine. Après l'accord, le
navigateur arrive sur une page inaccessible : copier son adresse et la coller dans le terminal.

Un alias déjà utilisé n'accepte que le même compte, ce qui renouvelle son autorisation. Pour y mettre un autre compte, retirer d'abord
l'ancien avec `vdrive account remove ALIAS`.

La première connexion crée `secrets/gitdrive.key`, qui chiffre les autorisations. **La sauvegarder à part** : sans
elle, il faut reconnecter les comptes.

### Écriture

L'écriture est demandée dès la connexion. **Un compte connecté en lecture seule par une version antérieure le reste** jusqu'à sa
reconnexion : « Autoriser l'écriture » sur la page « Comptes » ou dans la fenêtre d'ajout d'un drive, ou `account add` avec le même
alias. Vérifier d'abord que l'application a la portée ou la permission de l'étape 1.

VDrive se limite aux dossiers montés, ce qu'il vérifie auprès du fournisseur avant chaque modification. Depuis la console, vous pouvez
modifier leurs fichiers aussitôt. Les assistants n'écrivent que là où `write` est actif, pour tout l'espace (`share`) ou pour un
montage, avec une connexion qui a la portée `content.write`.

- Seuls les fichiers texte sont modifiables, pas les documents Google, Word, Excel ou PDF.
- Un fichier modifié entre-temps n'est jamais remplacé. Google n'offre pas de contrôle atomique : la version y est vérifiée juste
  avant l'écriture, et l'ancienne reste dans l'historique des versions du fichier.
- Une suppression met le fichier, ou le dossier avec tout son contenu, à la corbeille du drive.
- `move_items` déplace un lot dans le même montage sans télécharger les fichiers. Entre stockages, l'outil copie les
  fichiers ordinaires, vérifie les sources et met les originaux du drive à la corbeille. Les documents Google natifs
  restent dans leur montage. Voir les [limites et les résultats possibles](SPECIFICATIONS.md#déplacements-par-lot).
- `start_job` déplace, copie, renomme ou supprime un lot en arrière-plan, par groupes de 10 éléments au plus dans un drive. Si Google ou Microsoft limite les
  requêtes, le lot attend le délai demandé, puis reprend. Voir [Déplacer, copier, renommer ou supprimer par lot](SPECIFICATIONS.md#64-déplacer-copier-renommer-ou-supprimer-par-lot).
- Une copie dans un même montage Google est faite par Google, documents natifs compris. Dans OneDrive ou entre stockages, VDrive lit et renvoie
  les fichiers, 32 Mio au plus par élément. La source d'une copie peut être un compte connecté en lecture seule.
- Un renommage garde l'identifiant du fichier ou du dossier, donc ses liens de partage. Les noms suivent partout les règles de OneDrive.

### Versions précédentes

VDrive ne copie pas les versions : il lit celles que le fournisseur conserve, sans rien changer à leurs réglages.

| Fichier | Ce qui est disponible |
|---|---|
| Google, fichier ordinaire (texte, PDF, Word, image…) | Les versions sont listées pendant 30 jours environ. Google n'annonce comme **téléchargeables que celles marquées à conserver** (« Keep forever »), dans « Gérer les versions » de Google Drive. Pour les autres, VDrive essaie, puis indique le refus |
| Google Docs, Sheets, Slides | Versions exportées, 10 Mio au plus. Google peut omettre d'anciennes versions d'un document très modifié |
| OneDrive | Selon les réglages du compte ou de l'organisation |

Chez Google, l'historique exige que le compte connecté puisse modifier le fichier.

## 3. Choisir un dossier

```sh
docker compose exec vdrive vdrive account folders travail         # racine
docker compose exec vdrive vdrive account folders travail ID      # sous-dossiers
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
    write: true          # facultatif : les assistants peuvent modifier ce dossier
    exclude: ["/RH/**", "**/*.zip"]   # par nom
    exclude_folders:                  # par identifiant : reste exclu une fois renommé ou déplacé
      - {id: 1XyZ…, path: /Personnel}   # path est un simple rappel
  - path: /Ventes
    provider: onedrive
    account: travail
    drive_id: b!xyz…
    folder_id: 01DEF…
    index: fulltext
    mcp: excerpts
```

Pour un drive entier, `folder_id` est l'identifiant de sa racine. `root` convient aussi. La console évite de recopier ces identifiants, voir
[CONSOLE.md](CONSOLE.md#ajouter-un-dossier-dun-drive). Changer seulement `path` renomme le dossier dans l'espace, sans relire ses fichiers.

Si le manifeste contient `share`, `index`, `mcp` et `write` peuvent être omis : le montage suit les droits de tout l'espace.

Commiter, puis activer avec `docker compose exec vdrive vdrive workspace approve ESPACE`.
Un compte ajouté après l'activation est pris en compte en deux minutes au plus.

## Suivre et dépanner

`describe_workspace` donne l'état de chaque dossier, et `docker compose logs vdrive` le détail des erreurs.

| `reason` | Signification |
|---|---|
| `FIRST_READ_IN_PROGRESS` | Premier parcours du dossier en cours |
| `ACCOUNT_NOT_CONNECTED` | Aucun compte connecté sous cet alias, ou d'un autre fournisseur |
| `ACCESS_REVOKED` | Autorisation expirée ou retirée : « Reconnecter » dans la console, ou `account add` avec le même alias |
| `FOLDER_NOT_FOUND` | Dossier supprimé, inaccessible, ou identifiant erroné |
| `SOURCE_ERROR`, `ACCESS_NOT_VERIFIED` | Accès non vérifié depuis cinq minutes, nouvel essai automatique |

Un fichier peut aussi rester sans texte : `NO_TEXT_LAYER` (scan), `CONTENT_NOT_AVAILABLE` (téléchargement
interdit ou format sans contenu lisible), `TOO_LARGE`, `UNREADABLE_FILE` (endommagé, chiffré, ou trop coûteux à lire),
`DOWNLOAD_FAILED` (nouvel essai sous six heures).

## Retirer un accès

`vdrive account remove ALIAS` supprime l'autorisation enregistrée. Les textes indexés sont effacés dès la
vérification suivante, en deux minutes au plus. Retirer aussi l'application dans les paramètres de sécurité du
compte Google ou Microsoft. Retirer un compte ne modifie aucun fichier distant.
