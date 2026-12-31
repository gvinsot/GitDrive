# Utiliser la console

La console est l'interface du propriétaire. Elle écoute sur son propre port, <http://127.0.0.1:8081>. Elle n'est publiée
que par la stack de [PULSARCD.md](PULSARCD.md), ou par votre propre proxy selon la section suivante.

## Ouvrir

```sh
docker compose exec vdrive vdrive console key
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
drive : il se connecte ensuite, au moment d'ajouter un dossier. Côté Microsoft, sont admis les comptes personnels (Hotmail, Outlook) et,
si `GITDRIVE_MICROSOFT_TENANT` désigne une organisation, ceux de cette organisation. Un OneDrive personnel se connecte dans les deux cas.

La clé d'accès reste valable en secours. En créer une nouvelle ferme toutes les sessions.

## Travailler avec les fichiers

La console s'ouvre sur le choix d'un **espace**, puis sur son explorateur. La racine de l'espace est un dépôt Git local : chaque
création, modification ou suppression y est un commit, donc rien n'est perdu.

Dans la **colonne de gauche**, cliquer sur un dossier pour déplier son chemin et voir ses sous-dossiers. Sur petit écran, ouvrir
le menu en haut à gauche : il reste ouvert sur le dossier choisi, pour continuer à descendre. Toucher la page à côté du menu le ferme et
montre les fichiers. Cette navigation fonctionne dans le dépôt de l'espace, les sous-dépôts Git, Google Drive et OneDrive.
La colonne de droite liste uniquement les fichiers du dossier ouvert. Si le dossier ne contient que des sous-dossiers, elle indique
« Aucun fichier à ce niveau ».

La page « Comptes », ouverte depuis un espace, garde cette colonne dépliée sur le dossier que vous consultiez, y compris pendant la connexion
ou le retrait d'un compte. Cliquer sur un dossier ramène aux fichiers. « Historique », juste en dessous, montre les connexions et les actions, voir
[Historique de l'espace](#historique-de-lespace).

- **Nouveau → Fichier** : Markdown, YAML, JSON, CSV, texte, ou toute autre extension donnée dans le nom.
- **Lecture mise en forme** : Markdown rendu, JSON et YAML en arborescence repliable, CSV en tableau, texte des DOCX et XLSX.
  L'onglet « Source » montre le texte brut. Un Markdown trop long à mettre en forme (plus de deux secondes, ou plus de 64 Kio sans ligne
  vide) est montré ainsi, et la page le signale.
- **Aperçu par le navigateur** : images, son, vidéo, PDF et pages web, voir [Formats affichés](#formats-affichés).
- **Historique** : les versions précédentes d'un fichier, voir [Versions précédentes](#versions-précédentes).
- **Modifier** : jusqu'à 1 Mio. Si le fichier a changé entre-temps, l'enregistrement est refusé et votre texte vous est rendu.
- **Supprimer** : l'icône de corbeille supprime, après confirmation, un fichier depuis la liste ou sa page. Pour un dossier et tout
  son contenu, l'ouvrir d'abord : la corbeille est en haut à droite. L'élément reste dans l'historique Git ou la corbeille du drive.
  Les drives et sous-dépôts ajoutés dans ce dossier sont seulement retirés de l'espace, sans perdre de fichiers.
  La confirmation les nomme. Sur un drive ou un sous-dépôt ouvert, le bouton « Retirer » la remplace.
  Dans un drive, un dossier qui contient un [dossier exclu](#exclure-des-dossiers) n'est pas supprimé : il l'emporterait sans
  que la console le montre.
- **Nouveau → Dossier, Google Drive, OneDrive ou Sous-dépôt Git** ajoute un dossier à celui qui est ouvert, sans le quitter :

| Contenu | Effet |
|---|---|
| Dossier | Dossier vide du dépôt de l'espace |
| Google Drive, OneDrive | Ajoute le drive entier ou un de ses dossiers, modifiable, voir [Écriture](CONNECTEURS.md#écriture) et [Ajouter un dossier d'un drive](#ajouter-un-dossier-dun-drive) |
| Sous-dépôt Git, sans adresse | Nouveau dépôt modifiable, avec son propre historique |
| Sous-dépôt Git, avec une adresse | Copie en lecture seule de la branche par défaut d'un dépôt **public** en `https://`, actualisée toutes les deux minutes ou par « Actualiser » |

Un montage ne peut pas se trouver dans un dossier déjà partagé ou monté. Un fichier `README.md` s'affiche sous le contenu de son
dossier. La recherche porte sur les noms des dépôts Git, et sur les textes partagés avec les assistants.

Dans un drive, l'explorateur crée des fichiers et des dossiers, modifie les textes, et met les fichiers et les dossiers à la
corbeille du drive. La case « Les assistants peuvent créer, modifier et supprimer des fichiers » d'un
partage ne concerne que les assistants, pas la console.

Chaque dossier indique ce qu'en voient les assistants (« Invisible », « Noms visibles », « Textes lisibles »). Cliquer sur cette
étiquette pour modifier le partage ou retirer le dossier.

### Formats affichés

L'explorateur montre tout ce que le navigateur sait afficher, dans un dépôt comme dans un drive, quelle que soit la taille, sauf
pour un SVG ou une page web (10 Mio au plus) :

| Contenu | Formats | Affichage |
|---|---|---|
| Images | PNG, APNG, JPEG, GIF, WebP, AVIF, BMP, ICO, SVG ; HEIC, TIFF et JPEG XL selon le navigateur | Dans la page. Un SVG a aussi un onglet « Source » |
| Son | MP3, WAV, OGG, Opus, M4A, AAC, FLAC, WebA | Lecteur du navigateur |
| Vidéo | MP4, M4V, WebM, OGV, MOV, MKV | Lecteur du navigateur, qui ne charge que les passages lus |
| PDF | PDF | Visionneuse du navigateur. L'onglet « Texte » montre le texte extrait pour les assistants |
| Page web | HTML, XHTML, en UTF-8 | Isolée : ni script, ni formulaire, ni contenu venu d'un autre fichier ou d'un autre site. Onglet « Source » |

VDrive ne convertit rien : si le navigateur ne connaît pas l'encodage d'un son ou d'une vidéo, le lecteur reste inerte. Les autres
fichiers se téléchargent depuis un dépôt, ou s'ouvrent dans leur drive.

### Versions précédentes

Ouvrir un fichier, puis **Historique**. La liste donne la date, l'auteur et la taille de chaque version, avec la description du commit dans un
dépôt Git. Choisir une version pour voir :

| Onglet | Contenu |
|---|---|
| Changements | Lignes ajoutées et retirées par cette version. Fichiers texte de 2 Mio au plus |
| Écart avec l'actuelle | Tout ce qui a changé depuis cette version. Mêmes fichiers |
| Contenu, Source ou Texte | La version elle-même, affichée comme le fichier actuel |

Une image, un PDF, un document Word ou un tableur n'a que son contenu, sans comparaison. Dans un dépôt Git, la version choisie se télécharge.

L'historique suit le chemin du fichier : dans Git, il recommence après un déplacement ou un changement de nom. Dans un drive, il se limite à ce que
le fournisseur conserve, voir [CONNECTEURS.md](CONNECTEURS.md#versions-précédentes). Les images d'une ancienne page Markdown ne sont pas affichées,
car ce seraient celles d'aujourd'hui.

### Historique de l'espace

Le lien **Historique**, sous « Comptes » dans la colonne de gauche, montre qui s'est connecté à l'espace et ce qui y a été fait, du plus récent au
plus ancien : l'heure, la personne ou l'assistant, l'action, l'emplacement et, le cas échéant, l'échec. Le bouton « Historique » d'un fichier est autre
chose : il montre ses [versions précédentes](#versions-précédentes).

Pour ne voir qu'un dossier et tout ce qu'il contient, l'ouvrir à gauche, puis **Historique** et **Seulement « Dossier »**. **Voir tout l'espace** retire
le filtre.

| Qui | Ce qui est enregistré |
|---|---|
| Assistant | Ses connexions, ce qu'il liste, lit, cherche, crée, modifie, déplace ou supprime, et ses demandes refusées |
| Vous, dans la console | Vos connexions, et chaque modification : fichiers, dossiers, partage, connexions MCP, comptes. Pas vos consultations |
| Ligne de commande | Approbation, connexions MCP, comptes, clé d'accès |
| Autres | Connexion à la console refusée après Google ou Microsoft, avec l'adresse. Jeton MCP révoqué ou expiré qui sert encore |

- **Jamais enregistrés** : les termes d'une recherche, les textes lus ou écrits, les jetons. Une recherche figure donc sans ce qui était cherché.
- **Lignes regroupées** : dans une même heure, les lectures et connexions identiques forment une seule ligne, avec leur nombre (×12). Une modification
  a toujours la sienne. Un lot en arrière-plan a une ligne par élément traité.
- **Durée** : 30 jours, et 100 000 lignes au plus par espace. Le plus ancien est ensuite effacé. Le nom d'un fichier supprimé ou d'un drive retiré y
  reste donc visible jusque-là, pour vous seulement.
- **Ce qui touche tous les espaces**, comme les comptes et les connexions à la console, figure dans l'historique de chacun, sauf avec le filtre.
- **Ce qui n'y est pas** : ce qui est fait directement dans Git, Google Drive ou OneDrive, et ce qui a précédé la mise en place de cet historique.

L'historique suit le chemin : après un changement de nom ou un déplacement, les actions antérieures restent sous l'ancien. Dans Google Drive, deux
dossiers de même nom au même endroit partagent le même.

## Tout l'espace, de façon uniforme

Une connexion voit un espace entier : fichiers, sous-dépôts et drives, y compris ceux ajoutés plus tard. Personne n'y accède avant la
création d'une connexion, dont les droits cochés (voir, lire, lancer des lots, modifier) valent pour tout l'espace. Seul un dossier à qui
vous donnez ses propres droits fait exception.

### Laisser un assistant modifier des fichiers

Il faut **deux accords**, l'un pour l'espace, l'autre pour l'assistant :

1. **Partage et droits** : cocher « Les assistants peuvent créer, modifier et supprimer des fichiers », appliquer, puis approuver.
2. **Connexions MCP** : cocher « modifier les fichiers » à la création de la connexion ou, si elle existe déjà, par **Modifier**.

S'il manque le second, les deux pages le signalent, et l'assistant n'a que des outils de lecture. **Modifier** garde le même jeton, donc rien n'est à
changer dans l'assistant. L'effet est immédiat, mais il faut ouvrir une nouvelle conversation pour que l'assistant relise la liste de ses outils. S'il
ne les voit toujours pas, déconnecter puis reconnecter VDrive dans ses réglages.

### Ouvrir un ancien espace

Un espace plus ancien était partagé dossier par dossier. Son ouverture est déjà préparée : « Les assistants ne voient pas encore tout
l'espace » s'affiche sur ses pages jusqu'à votre accord. **Relire et approuver** liste ce qui change, puis un bouton l'active :

- les droits propres aux dossiers sont remplacés, donc un dossier « Invisible » devient visible ;
- les exclusions sont conservées ;
- le droit de modifier les fichiers n'est pas étendu. Pour l'accorder partout, cocher la case sous « Tout l'espace », puis approuver ;
- pour garder un dossier privé, cliquer sur son nom dans la liste, ou sur son étiquette dans l'explorateur, et choisir « Invisible »
  **avant** d'approuver.

## Ajouter un dossier d'un drive

Tout se passe dans une fenêtre, au-dessus du dossier où l'ajout est fait. Les applications OAuth doivent exister, voir
[CONNECTEURS.md](CONNECTEURS.md).

1. **Nouveau → Google Drive** ou **OneDrive**. Si aucun compte n'est connecté, la page d'accord du fournisseur s'ouvre aussitôt,
   puis ramène à la fenêtre. Seule une console non publiée demande de copier une adresse.
2. Choisir ce qui est ajouté :
   - **Ajouter tout le drive**, avec ce qui y sera créé plus tard ;
   - **Tout sauf certains dossiers…**, voir [Exclure des dossiers](#exclure-des-dossiers) ;
   - **Ajouter**, sur la ligne d'un dossier. Cliquer sur un nom ouvre le dossier pour chercher plus loin.

Le dossier prend le nom qu'il a dans le drive, un drive entier celui que vous donnez, voir [Nommer un drive](#nommer-un-drive). Il suit les
droits de tout l'espace. La fenêtre permet un autre choix. « Nom, exclusions, aperçu… » règle le reste et liste ce qui sera inclus, sans rien enregistrer.

Le compte est connecté en lecture et en écriture. S'il l'a été en lecture seule par une version antérieure, « Autoriser l'écriture »,
dans la fenêtre ou sur la page « Comptes », demande un nouvel accord au fournisseur.

« Autre compte » en connecte un de plus. L'alias qui le désigne dans le manifeste est choisi automatiquement (`google-drive`,
`google-drive-2`…). Si une autorisation expire, « Reconnecter » apparaît à l'ouverture du dossier et sur la page « Comptes », et
refuse un autre compte que celui d'origine, même s'il porte le même nom. Pour en changer, retirer d'abord le compte. C'est aussi ce qu'il
faut faire si VDrive répond qu'un compte OneDrive connecté par une version antérieure ne peut pas être vérifié.

### Nommer un drive

Plusieurs drives du même fournisseur se distinguent par leur nom, dans la console comme pour les assistants. Il se choisit dans « Tout le
drive », au moment de l'ajout. Un nom libre est proposé : « OneDrive », puis « OneDrive 2 »…

Pour le changer, ouvrir le drive, puis **Renommer**. Cela vaut aussi pour un seul dossier d'un drive. Rien n'est renommé chez Google ou
Microsoft, et les textes ne sont pas relus. Les assistants voient l'ancien nom jusqu'à votre approbation dans « Partage et droits ». Le compte
utilisé est rappelé sous le nom : « OneDrive · Moi ».

### Exclure des dossiers

Cocher les dossiers à laisser de côté, à n'importe quel niveau : ouvrir un dossier garde les cases déjà cochées. Tout le reste est inclus, même
ce qui sera ajouté plus tard. Le choix se modifie ensuite par l'étiquette « Exclure des dossiers » ou « Sauf N dossiers », en haut du
dossier ajouté, puis s'approuve comme tout changement de partage.

| | Dossiers exclus | Motifs exclus |
|---|---|---|
| Où | Cases à cocher, drives seulement | « Nom, exclusions, aperçu… » ou page de partage |
| Portent sur | Un dossier précis, même renommé ou déplacé | Des noms, comme `/RH/**` ou `**/*.zip` |
| Cachés | Aux assistants et dans la console | Aux assistants seulement |

Un fichier sorti d'un dossier exclu vers un dossier inclus devient visible.

Google Drive admet `/` dans un nom. Un motif s'applique alors au nom entier comme à ses parties : `/*.xlsx` et `/Paie 01/**` cachent tous deux
le fichier « Paie 01/2026.xlsx ».

### Retirer un drive

Ouvrir le dossier ajouté, puis **Retirer**. Aucun fichier du drive n'est supprimé, et le dossier peut être ajouté de nouveau. S'il était
partagé, les assistants le voient jusqu'à votre approbation dans « Partage et droits ». Le retrait est aussi proposé quand le dossier ne
s'ouvre plus : compte retiré, autorisation expirée, dossier supprimé du drive.

## Donner ses propres droits à un dossier

1. Cliquer sur l'étiquette du dossier et choisir ce qui est visible, à la place des droits de tout l'espace. Pour un drive, ce
   choix peut être fait dès l'ajout.
2. Dans « Partage et droits », relire les changements, puis **approuver**. Sans approbation, rien ne change.

Chaque modification est un commit de `.gitdrive.yaml` dans le dépôt de l'espace. La console refuse d'écrire si ce
fichier contient des changements non commités, et n'inclut jamais vos autres fichiers. Si le manifeste change après son
affichage, l'approbation est refusée et la relecture recommence.

## Vérifier ce que voit un assistant

« Vue des assistants » montre les réponses des outils MCP pour la connexion choisie : dossiers, noms,
recherche et textes. Les connexions fictives servent à vérifier un réglage avant de créer un jeton.
