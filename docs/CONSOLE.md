# Utiliser la console

La console est l'interface du propriétaire. Elle écoute sur son propre port, <http://127.0.0.1:8081>. Elle n'est publiée
que par la stack de [PULSARCD.md](PULSARCD.md), ou par votre propre proxy selon la section suivante.

## Ouvrir

```sh
docker compose exec gitdrive gitdrive console key
```

La clé n'est affichée qu'une fois : la garder dans un gestionnaire de mots de passe. Relancer la commande crée une
nouvelle clé, annule la précédente et ferme les sessions ouvertes. Une session dure 12 heures au plus.

Depuis une autre machine, passer par un tunnel, puis ouvrir la même adresse :

```sh
ssh -L 8081:127.0.0.1:8081 mon-serveur
```

Derrière un proxy HTTPS privé, ajouter son nom d'hôte à `GITDRIVE_CONSOLE_HOSTS`. Le proxy doit transmettre l'en-tête
`Host` d'origine.

## Publier avec une connexion Google ou Microsoft

1. Définir `GITDRIVE_PUBLIC_URL`, par exemple `https://drive.vinsot.fr`, et `GITDRIVE_OWNER_EMAILS`, la liste des adresses
   admises. Toute adresse listée a **tous les droits** sur la console.
2. Créer les applications OAuth de type web, voir [CONNECTEURS.md](CONNECTEURS.md).
3. Relayer ce nom en HTTPS vers le port 8081, sauf `/mcp` qui va au port 8080. `compose.remote.yaml` ne le fait pas.

La page d'accueil propose alors « Continuer avec Google » et « Continuer avec Microsoft ». Se connecter ne donne pas accès au
drive : il se connecte ensuite, depuis la page « Comptes ». Côté Microsoft, sont admis les comptes personnels (Hotmail, Outlook) et,
si `GITDRIVE_MICROSOFT_TENANT` désigne une organisation, ceux de cette organisation. La clé d'accès reste valable en secours.
En créer une nouvelle ferme toutes les sessions.

## Travailler avec les fichiers

La console s'ouvre sur le choix d'un **espace**, puis sur son explorateur. La racine de l'espace est un dépôt Git local : chaque
création, modification ou suppression y est un commit, donc rien n'est perdu.

- **Nouveau → Fichier** : Markdown, YAML, JSON, CSV, texte, ou toute autre extension donnée dans le nom.
- **Lecture mise en forme** : Markdown rendu, JSON et YAML en arborescence repliable, CSV en tableau, texte des PDF, DOCX et XLSX,
  images. L'onglet « Source » montre le texte brut.
- **Modifier** : jusqu'à 1 Mio. Si le fichier a changé entre-temps, l'enregistrement est refusé et votre texte vous est rendu.
- **Nouveau → Dossier, drive ou dépôt** propose quatre contenus :

| Contenu | Effet |
|---|---|
| Dossier local | Dossier vide du dépôt de l'espace |
| Google Drive, OneDrive | Monte un dossier du drive, en lecture seule. Le compte se connecte au passage |
| Sous-dépôt Git, sans adresse | Nouveau dépôt modifiable, avec son propre historique |
| Sous-dépôt Git, avec une adresse | Copie en lecture seule de la branche par défaut d'un dépôt **public** en `https://`, actualisée toutes les deux minutes ou par « Actualiser » |

Un montage ne peut pas se trouver dans un dossier déjà partagé ou monté. Un fichier `README.md` s'affiche sous le contenu de son
dossier. La recherche porte sur les noms des dépôts Git, et sur les textes partagés avec les assistants.

Chaque dossier indique ce qu'en voient les assistants (« Invisible », « Noms visibles », « Textes lisibles »). Cliquer sur cette
étiquette pour modifier le partage ou démonter le dossier.

## Exposer un dossier

Un dossier local se partage depuis son étiquette « Invisible ». Pour un drive, partir de « Nouveau dossier », ou :

1. **Connecter un compte** depuis la page « Comptes ». Les applications OAuth doivent exister, voir [CONNECTEURS.md](CONNECTEURS.md).
2. **Parcourir** le compte et choisir « Monter ce dossier ».
3. Régler les exclusions et **actualiser l'aperçu** : il liste ce qui sera inclus, sans rien enregistrer.
4. **Monter le dossier.** Un nouveau montage est invisible par défaut (`off`).
5. Dans « Partage et droits », relire les changements, puis **approuver**. Sans approbation, rien ne change.

Chaque modification est un commit de `.gitdrive.yaml` dans le dépôt de l'espace. La console refuse d'écrire si ce
fichier contient des changements non commités, et n'inclut jamais vos autres fichiers. Si le manifeste change après son
affichage, l'approbation est refusée et la relecture recommence.

## Vérifier ce que voit un assistant

« Vue des assistants » montre les réponses des outils MCP pour la connexion choisie : dossiers, noms,
recherche et textes. Les connexions fictives servent à vérifier un réglage avant de créer un jeton.
