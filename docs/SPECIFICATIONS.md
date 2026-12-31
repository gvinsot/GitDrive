# VDrive — Serveur MCP pour Google Drive, OneDrive et Git

**Spécifications fonctionnelles et techniques · Proposition v0.3 · 27 décembre 2026**

Les corrections apportées à la v0.1 sont listées en [annexe A](#annexe-a--corrections-de-la-v02), les décisions du propriétaire en [annexe B](#annexe-b--décisions-du-propriétaire-v03). L’ordre de réalisation détaillé et l’avancement sont dans [PLAN.md](PLAN.md).

## 1. Objectif et décisions de départ

VDrive est un service Docker auto-hébergé qui permet à Claude et, plus tard, à ChatGPT et aux autres clients du Model Context Protocol (MCP) de travailler sur des dossiers choisis par leur propriétaire. L’utilisateur peut poser une question, faire vérifier l’ensemble d’un corpus, obtenir les pièces justificatives et conserver un rapport dans Git, sans sélectionner manuellement chaque fichier.

**Principe de conception** — L’assistant décide quoi chercher et comment interpréter les résultats. VDrive parcourt les sources, contrôle les accès, exécute les traitements volumineux et restitue des réponses courtes et vérifiables. La taille du corpus ne doit pas déterminer la taille du message envoyé au modèle.

Le premier déploiement vise une personne qui utilise plusieurs comptes personnels et professionnels. Un même serveur peut héberger plusieurs espaces isolés. Un espace peut réunir plusieurs comptes explicitement autorisés. Toute connexion MCP est limitée à un seul espace.

| Décision proposée pour la V1 | Conséquence pour l’utilisateur |
|---|---|
| VDrive lit Google Drive, OneDrive et Git. L’écriture, désactivée par défaut, s’active pour un espace entier ou par dossier (annexe B). | Sans cette activation, l’assistant ne modifie aucune source. |
| Chaque espace dispose d’une racine Git locale. | Les montages et les productions approuvées ont un historique consultable. |
| La recherche et les calculs de base fonctionnent sans modèle embarqué ni clé d’API d’IA. | Le serveur reste utilisable sur un petit serveur domestique. |
| Une recherche classée et un parcours exhaustif ont des contrats distincts. | Une sélection des meilleurs résultats ne peut pas être présentée comme une vérification de tout le corpus. |
| Les traitements longs sont persistants. | L’utilisateur peut fermer sa conversation et reprendre le travail avec un identifiant. |

**Limite de confidentialité** — L’auto-hébergement garde l’index sous le contrôle du propriétaire. Tout texte, nom de fichier ou résultat renvoyé à un assistant distant peut être traité par son fournisseur. L’interface montre ce qui peut sortir de chaque espace avant activation. Une révocation ne rappelle pas les données déjà transmises.

## 2. Parcours de référence

### 2.1 Retrouver un passage et le citer

> « Dans les contrats du projet Atlas, quelles clauses mentionnent une reconduction tacite ? Donne-moi les références exactes et les exceptions. »

L’assistant identifie le dossier des contrats d’Atlas, recherche les expressions pertinentes, puis lit les paragraphes autour des occurrences. Chaque extrait porte l’identifiant du document, sa version, sa page ou sa section et un lien vers la source. Une recherche de pertinence produit une sélection. Pour vérifier tous les contrats, l’assistant lance un parcours par lot avec des critères explicites. Une recherche littérale ne garantit pas la détection de toutes les formulations juridiques équivalentes.

### 2.2 Calculer sur plusieurs millions de lignes

> « Sur tous les exports de ventes 2025 de Google Drive et OneDrive, calcule le chiffre d’affaires HT par mois et par devise. Donne-moi aussi les fichiers écartés. »

VDrive établit la liste des fichiers à traiter, vérifie les colonnes, filtre les lignes sur la date de vente et additionne les montants décimaux côté serveur. L’assistant reçoit un tableau agrégé, les nombres de fichiers et de lignes traités, les anomalies et les références permettant de vérifier chaque groupe. Il peut demander le détail d’un mois sans relire toutes les ventes.

### 2.3 Produire un livrable traçable

> « Prépare une synthèse Markdown dans le dossier Rapports et montre-moi les différences avec celle du trimestre précédent. »

L’assistant lit la version Git existante et prépare une modification. La console présente le diff, les sources et les éventuelles lacunes. Le propriétaire approuve le contenu exact avant la création du commit. Un second assistant autorisé dans le même espace peut retrouver le rapport et consulter ses sources.

## 3. Périmètre du produit

| Domaine | V1 indispensable | Évolutions |
|---|---|---|
| Sources | Plusieurs Google Drive personnels et Workspace, OneDrive personnels et professionnels, fichiers locaux Git | Drives partagés Google, bibliothèques SharePoint supplémentaires, NAS, S3 |
| Accès | MCP sur HTTP, interface web d’administration et d’exploration | Adaptateur local stdio, CLI |
| Recherche | Métadonnées, texte intégral, filtres, extraits sourcés | Recherche hybride lexicale et vectorielle, OCR |
| Analyse | Inventaire, comptage, occurrences littérales, agrégations CSV, suivi des lots | Extraction structurée par modèle local, analyse multi-feuilles et Parquet |
| Écriture | Brouillons et commits locaux après validation | **V2 :** synchronisation bidirectionnelle avec Google Drive et OneDrive, résolution de conflits |
| Utilisateurs | Un propriétaire, plusieurs espaces et connexions révocables | Utilisateurs multiples avec identités et permissions déléguées distinctes |

Le clonage intégral des drives, l’exécution libre de scripts et la sauvegarde de toutes les versions cloud sont hors du périmètre initial.

**Synchronisation, prévue en V2** — La V1 permet des écritures directes, demandées par l’utilisateur, mais aucune copie automatique entre Git et les clouds. La V2 ajoutera une synchronisation bidirectionnelle, activée dossier par dossier. Elle exigera des autorisations OAuth d’écriture distinctes, une règle explicite de conflit et de suppression, une simulation avant le premier passage et un moyen de restauration. Pour ne pas la bloquer, la V1 conserve dès maintenant l’identifiant distant, la version observée et le curseur de changements de chaque document.

## 4. Espaces, montages et racine Git

### 4.1 Configuration web

1. Créer le compte propriétaire, puis un espace, par exemple « Atlas ».
2. Connecter un ou plusieurs comptes par OAuth. Afficher l’identité, l’organisation, les autorisations réellement demandées et les éventuelles restrictions administratives.
3. Sélectionner des dossiers et les placer dans l’arborescence virtuelle. Montrer les fichiers et sous-dossiers inclus avant indexation. Permettre l’exclusion de sous-arbres (`/RH/**`) et d’extensions (`**/*.zip`). Un drive peut être monté en entier, ou en entier sauf des dossiers choisis.
4. Choisir pour chaque montage ce qui est indexé localement et ce qui peut être transmis par MCP. Par défaut, un nouveau montage suit les droits de tout l’espace.
5. Contrôler l’indexation, puis simuler la vue d’une connexion Claude. Créer une connexion en lui donnant des droits explicites.
6. Tester la recherche et la lecture d’un extrait. Proposer une vérification des autorisations, de la dernière synchronisation et de l’accessibilité réseau en cas d’échec.

L’explorateur réunit les fichiers locaux et distants. Il indique leur origine, leur disponibilité, leur date d’indexation, les erreurs et les droits de la connexion sélectionnée. Retirer un montage ne supprime aucun fichier distant.

### 4.2 Exemple de manifeste versionné

Le dépôt de l’espace contient un fichier `.gitdrive.yaml`. Les identifiants ci-dessous sont fictifs. Les alias de comptes sont associés aux secrets dans la base privée du serveur.

```yaml
version: 1
workspace: atlas
mounts:
  - path: /Notes
    provider: git
    index: fulltext
    mcp: excerpts
  - path: /Contrats
    provider: google_drive
    account: google_pro
    folder_id: gd_123
    index: fulltext
    mcp: excerpts
    exclude: ["/RH/**"]
  - path: /Ventes/France
    provider: onedrive
    account: microsoft_pro
    drive_id: od_456
    folder_id: od_789
    index: metadata
    mcp: aggregates
  - path: /Ventes/Belgique
    provider: google_drive
    account: google_pro
    folder_id: gd_987
    index: metadata
    mcp: aggregates
outputs:
  - path: /Rapports
    formats: [md, csv, json]
    approval: required
    index: fulltext
    mcp: excerpts
```

- Un montage associe un chemin à une identité distante, ou, avec `provider: git`, au dossier de même chemin dans le dépôt de l’espace. Sans `share`, un fichier Git qui n’appartient à aucun montage ni à aucune sortie n’est ni indexé ni visible par MCP. Aucun lien symbolique du système hôte n’est suivi. Les exclusions sont relatives à la racine du montage. `*` désigne une partie d’un segment de chemin et `**` un nombre quelconque de segments.
- `exclude_folders`, réservé aux drives, liste des dossiers qui ne sont pas montés : `id`, leur identifiant chez le fournisseur, et `path`, simple rappel de leur emplacement. L’identifiant seul fait foi : un dossier renommé ou déplacé reste exclu, avec son contenu. Ces dossiers sont absents pour tous, propriétaire compris, alors que `exclude` ne les cache qu’aux assistants.
- `provider: git_repository` monte un dépôt Git séparé, rangé à côté de celui de l’espace. `repository` est son identifiant, attribué par la console. `url`, facultative, est l’adresse `https://` publique dont il est la copie en lecture seule. Sans elle, le dépôt est local et modifiable.
- Les sorties portent aussi un mode `index` et un mode `mcp`, `off` par défaut. Sans cela, un rapport approuvé ne pourrait pas être relu par un assistant.
- `share`, facultatif, ouvre tout l’espace à ses connexions : `index` (`fulltext` par défaut), `mcp` (`metadata` ou `excerpts`) et `write`. La racine `/` couvre alors les fichiers Git qui n’appartiennent à aucun montage ni à aucune sortie. Un montage ou une sortie suit ces droits, sauf pour les clés qu’il fixe lui-même. Un espace neuf est créé avec `share`. Un ancien manifeste sans `share` ne montre que ses montages et ses sorties : la console propose de l’ouvrir en entier, avec les mêmes droits partout, sans étendre `write`. Rien ne change avant l’approbation.
- `write: true`, absent par défaut, permet aux assistants de créer, modifier et supprimer des fichiers et des dossiers du montage. Il exige `mcp: metadata` ou `mcp: excerpts`, et est refusé sur la copie d’une `url`. Il n’existe pas sur les sorties, qui exigent une approbation.
- Le serveur interdit les chevauchements de montages, les collisions avec les sorties et les chemins ambigus. Il conserve les noms originaux et différencie les homonymes par identifiant.
- Un renommage distant conserve l’identité du document dans le même drive. Un déplacement hors du périmètre retire le document de la vue. Les raccourcis externes sont ignorés par défaut.
- L’indexation `metadata` conserve les attributs utiles. Le mode `fulltext` ajoute le texte extrait. Le traitement temporaire du contenu pour calculer des agrégats nécessite une autorisation distincte, accordée ici par `mcp: aggregates`.
- Les modes MCP sont `off`, `metadata`, `aggregates` et `excerpts`. Ils ne forment pas une échelle : `aggregates` autorise des calculs que `metadata` interdit, mais masque les noms de fichiers que `metadata` montre. Le mode agrégé interdit les lignes individuelles, extraits, valeurs libres et noms de fichiers. Il permet des références opaques aux anomalies. Le propriétaire voit le détail dans la console.

| Capacité | `off` | `metadata` | `aggregates` | `excerpts` |
|---|---|---|---|---|
| Racine visible dans `describe_workspace` | non | oui | oui | oui |
| `list_files`, `search` sur les noms, lot `inventory` | non | oui | non | oui |
| `search` sur le texte, `fetch`, lot `find_terms` | non | non | non | oui |
| Lot `aggregate_csv` sur un profil validé | non | non | oui | oui |

- `mcp: excerpts` sur un montage en `index: metadata` est refusé à la validation, car aucun texte ne serait disponible.
- Le manifeste déclare un maximum. Les permissions actives restent sous le contrôle de la console. Restaurer un ancien commit ou importer un manifeste ne réactive jamais un compte, un droit ou une connexion sans validation.

Git conserve la structure, les fichiers locaux et les productions approuvées. Le cache, l’index, les jetons, les fichiers temporaires et les copies cloud restent hors du dépôt. Un clone restitue les éléments versionnés. Reconnecter les fournisseurs et reconstruire l’index reste nécessaire.

## 5. Contrat MCP

### 5.1 Accès et compatibilité

Le serveur expose `/mcp` en **Streamable HTTP**. L’implémentation utilise un SDK MCP maintenu, précise les versions prises en charge dans chaque livraison et teste le protocole réellement utilisé par chaque client. La révision 2026-07-28 est sans session : chaque requête porte sa version et ses capacités, et le serveur n’émet aucune requête vers le client. Le serveur accepte aussi les révisions antérieures fondées sur `initialize`. Aucun état fonctionnel ne dépend donc d’une session MCP. Les fonctions essentielles passent par les outils `tools/list` et `tools/call`. Aucune interface intégrée, ressource MCP, notification en arrière-plan ou extension de tâches n’est indispensable.

| Client visé | Chemin de connexion | Vérification avant mise en service |
|---|---|---|
| Client MCP exécuté sur le réseau local | Adresse privée accessible au processus client | Authentification et test d’un appel en lecture |
| Claude avec connecteur distant | URL HTTPS sur le port 443 accessible depuis Anthropic ou tunnel compatible | Autorisation du connecteur, authentification OAuth ou jeton fixe dans l’en-tête `Authorization`, recherche et lecture |
| ChatGPT avec application MCP personnalisée (après la V1) | URL HTTPS accessible depuis OpenAI ou tunnel compatible | Offre Business, Enterprise ou Edu et client web selon la documentation consultée, OAuth, découverte des outils et test de lecture |

**Risque produit** — Une personne qui ne dispose que d’une offre ChatGPT individuelle ne peut pas, à cette date, connecter un serveur MCP personnalisé. ChatGPT est donc reporté après la V1.

Un connecteur distant ne peut pas utiliser directement le `localhost` du serveur personnel. Le mode distant est désactivé à l’installation. Lorsqu’il est activé, seuls le point d’accès MCP et les routes nécessaires à l’authentification sont publiés. La console d’administration reste privée, sauf publication décidée par le propriétaire (annexe B). Les capacités des clients évoluent, voir les [références techniques](#12-références-techniques).

### 5.2 Outils de la V1

Les entrées et sorties sont décrites par JSON Schema et validées côté serveur. Les paramètres optionnels portent un `?`. Les noms sont stables. Le serveur ne présente que les outils accessibles au jeton et revérifie les droits à chaque appel.

| Outil | Entrées principales | Réponse utile |
|---|---|---|
| `describe_workspace` | aucune | Identifiants des racines, commit courant, modes, profils, quotas, formats, fraîcheur et lacunes |
| `list_files` | `folder_id, filters?, cursor?, limit?` | Enfants directs autorisés, type, version et curseur |
| `search` | `query, folder_ids?, filters?, cursor?, limit?` | Résultats classés avec `id, title, url`, version et extrait si permis |
| `fetch` | `id, version?, locator?, cursor?, max_chars?` | Texte borné, repères, version effectivement lue et suite éventuelle |
| `list_versions` | `id, cursor?, limit?` | Versions du fichier, de la plus récente à la plus ancienne : `version`, date, taille, version actuelle ou non |
| `read_version` | `id, version, view?, compare_to?, cursor?, max_chars?` | Texte de la version ou, avec `view: diff`, différences au format unifié avec `compare_to`, par défaut la version d’avant |
| `start_job` | `selection` ou `items`, `operation, idempotency_key?, dry_run?, confirm?`, ou `retry_of` (clé obligatoire hors simulation) | Estimation ou plan si simulation, sinon identifiant durable et état initial |
| `get_job` | `job_id` | Progression, couverture, erreurs, prochain délai de consultation conseillé |
| `read_result` | `job_id, view?, group_id?, cursor?, limit?` | Synthèse, groupes, références, résultat de chaque élément ou anomalies, paginés selon les droits |
| `cancel_job` | `job_id` | Demande d’arrêt définitif et dernier point validé, à des fins de diagnostic |
| `create_file` | `folder_id, name, content` | Identifiant, chemin et version du fichier créé |
| `update_file` | `id, version, content` | Nouvelle version. Échoue si `version` n’est plus la version courante |
| `create_folder` | `folder_id, name` | Identifiant et chemin du dossier |
| `move_items` | `folder_id, items: [{id, version?}]` | Déplacement par lot vers un dossier commun. Résultats ordonnés et avertissements |
| `delete_file` | `id, version` | Fichier mis à la corbeille du drive, ou retiré par un commit |
| `delete_folder` | `folder_id, recursive?` | Dossier mis à la corbeille du drive, ou retiré par un commit. Sans `recursive`, un dossier non vide est refusé. Une racine, ou un dossier qui contient un élément invisible pour la connexion, l’est toujours |
| `propose_change` | `path, base_commit, content, source_refs, idempotency_key` | Identifiant du brouillon, aperçu du diff et état de validation |
| `get_change` | `change_id` | État du brouillon et identifiant du commit après approbation |

**Règles communes**

- Les outils sont communs à tous les stockages : ni leurs entrées ni leurs réponses ne dépendent du fournisseur.
- Le contexte d’espace et l’identité proviennent du jeton. L’assistant ne peut pas les substituer par des paramètres. Les identifiants opaques ne constituent jamais une preuve d’autorisation.
- La recherche accepte une expression ou des termes et des filtres structurés sur le type, l’extension et la date de modification. Les dates sont en ISO 8601, les intervalles sont fermés à gauche et ouverts à droite. Le tri est stable avec départage par identifiant.
- Les outils de découverte retournent 20 éléments par défaut, 100 au maximum. Un appel de lecture restitue au plus 12 000 caractères Unicode. La réponse sérialisée est plafonnée à 64 Kio (65 536 octets), ce qui peut réduire le nombre de caractères rendus. Renvoyer un curseur si l’une des limites est atteinte. Aucun contenu n’est coupé silencieusement.
- Sur un montage en `metadata`, `search` ne porte que sur les noms et `fetch` renvoie `POLICY_DENIED`.
- Une version précédente suit les droits actuels du fichier : la lire exige `content.read` et le mode `excerpts`. Elle doit figurer dans l’historique du fichier demandé. Les outils ne révèlent ni auteur, ni message de commit, ni ancien chemin. Les différences ne portent que sur les fichiers texte.
- Le curseur opaque est lié à la requête, à l’identité, aux permissions et à la génération d’index ou, pour les versions, à l’état de l’historique. Il expire après 15 minutes. Un changement incompatible renvoie `CURSOR_EXPIRED` et demande une nouvelle lecture.
- Les résultats sont fournis sous forme structurée et dans une représentation textuelle JSON équivalente pour les clients qui en ont besoin. Le plafond s’applique à l’ensemble. Seuls les outils sans effet de bord sont déclarés en lecture seule.
- Un client limité à la recherche et à la lecture peut utiliser `search` et `fetch`. Les opérations par lot exigent un client capable d’appeler les outils correspondants. La console peut aussi lancer un lot et en afficher les résultats.

#### Déplacements par lot

`move_items` est une écriture synchrone, contrôlée en bloc. Pour un traitement en arrière-plan, avec un résultat par élément et une reprise, voir le [§6.4](#64-déplacer-copier-renommer-ou-supprimer-par-lot). Prendre les identifiants opaques dans `list_files` et fournir la version des fichiers
uniquement. Un dossier emporte tous ses descendants, y compris les dossiers vides. Les sources peuvent provenir de plusieurs
stockages de l'espace. Pour plusieurs destinations, envoyer un lot par dossier cible.

- Vérifier `content.write`, la politique approuvée et chaque compte en écriture. Entre racines, exiger aussi `content.read`
  et le mode `excerpts` à la source pour empêcher de rendre lisible un contenu limité aux métadonnées.
- Refuser les racines, les sous-arbres contenant une autre racine ou un élément invisible, les doublons, les sélections
  imbriquées et les cycles. Conserver les noms sans fusion ni écrasement. Une version ou une destination invalide détectée
  lors du contrôle préalable interrompt le lot entier sans écriture.
- Accepter de 1 à 100 sélections et jusqu'à 1 000 entrées au total, marqueurs Git compris. Limiter le parcours de chaque
  arbre distant à 100 dossiers et le volume des copies à 32 Mio par appel. Un déplacement natif dans un montage de drive
  ne consomme aucun octet de ce quota. Réduire le lot en cas de `LIMIT_EXCEEDED`.
- Sur un même dépôt, regrouper ajouts et retraits dans un commit. Entre stockages, attendre la confirmation des copies
  avant de retirer les originaux par commit ou mise à la corbeille. Vérifier de nouveau les sources. Un export de document
  natif, qui peut perdre des informations, ne remplace jamais l'original.

Un échec sans écriture confirmée suit le §5.4. Après une première écriture confirmée, une interruption ajoute son code à
`warnings`. La réponse contient un tableau `items` dans l'ordre initial, avec l'identifiant `id` à destination quand il
est connu. Il n'y a pas de transaction distribuée. Relire les deux emplacements avant toute reprise.

| `status` | État de la demande |
|---|---|
| `moved` | Déplacement confirmé |
| `copied` | Copie confirmée, original conservé |
| `partial` | Copie commencée et incomplète, original conservé |
| `unconfirmed` | Réponse du fournisseur absente ou insuffisante, vérifier le résultat |
| `skipped` | Aucun changement confirmé pour cet élément |

### 5.3 Exemple de résultat de lecture

Exemple fictif du contenu métier renvoyé par `fetch`, sans enveloppe JSON-RPC. Une page est numérotée à partir de 1. Le lien canonique respecte les permissions du fournisseur.

```json
{
  "id": "doc_42",
  "title": "Contrat maintenance Atlas.pdf",
  "url": "https://drive.google.com/open?id=example42",
  "version": "rev_17",
  "locator": {"page": 8, "section": "7.2"},
  "text": "Le contrat est renouvelé par tacite reconduction pour douze mois.",
  "indexed_at": "2026-12-27T09:00:00Z",
  "truncated": false,
  "next_cursor": null
}
```

Si la version demandée a disparu, retourner `VERSION_UNAVAILABLE`. Ne jamais substituer le texte courant à une citation historique. Un lien distant peut ouvrir la dernière version, ce que l’interface signale si elle diffère de la version citée.

### 5.4 Erreurs et reprise

Les erreurs du protocole suivent MCP. Les échecs métier passent par un résultat d’outil en erreur avec `code`, `message`, `retryable`, `request_id` et, si pertinent, `retry_after_seconds`.

| Code | Comportement attendu |
|---|---|
| `NOT_FOUND` | Même réponse pour un objet absent ou hors périmètre |
| `POLICY_DENIED` | Opération interdite sur un périmètre connu, indiquer les opérations permises |
| `INDEX_INCOMPLETE` | Signaler les limites, proposer d’attendre ou de réduire le périmètre |
| `RATE_LIMITED` / `SOURCE_UNAVAILABLE` | Respecter le délai de reprise, conserver le travail déjà effectué |
| `LIMIT_EXCEEDED` | Préciser le plafond atteint et proposer une subdivision |
| `INVALID_ARGUMENT` | Paramètre mal formé ou hors bornes, indiquer la contrainte |
| `CURSOR_EXPIRED` | Recommencer la lecture ou la recherche sans curseur |
| `VERSION_UNAVAILABLE` | La version citée n’existe plus, ne pas substituer la version courante |
| `IDEMPOTENCY_CONFLICT` | Clé déjà utilisée avec un autre corps, choisir une nouvelle clé |
| `VERSION_CONFLICT` | Relire la version et produire une nouvelle proposition |
| `ALREADY_EXISTS` | Un élément porte déjà ce nom : le modifier, ou choisir un autre nom |
| `WRITE_UNCONFIRMED` | Résultat de l’écriture inconnu : vérifier le dossier avant de recommencer |
| `RESULT_EXPIRED` | Proposer de relancer le traitement avec une nouvelle sélection |

## 6. Traitements à grande échelle

### 6.1 Choix du mode

| Besoin | Méthode | Garantie |
|---|---|---|
| Trouver des passages utiles | `search` puis `fetch` | Classement de pertinence, sélection potentiellement incomplète |
| Vérifier une liste de termes dans chaque fichier | Lot `find_terms` | Tous les textes extractibles de la sélection sont examinés, avec liste des échecs |
| Compter les fichiers par type ou par mois | Lot `inventory` | Comptage sur une génération d’index identifiée |
| Calculer une somme ou une moyenne sur des lignes CSV | Lot `aggregate_csv` | Parcours en flux, compteurs de lignes et règles de rejet explicites |
| Déplacer, copier, renommer ou supprimer jusqu’à 100 fichiers et dossiers | Lot `move`, `copy`, `rename` ou `delete` | Un résultat par élément, reprise de ce qui n’est pas fait. Pas d’annulation en bloc |
| Comprendre le sens de chaque document | Extension d’analyse sémantique par lot | À qualifier sur un corpus annoté avant activation |

Une sélection contient des `folder_ids` et des filtres, ou une liste de `document_ids`. Elle ne reprend jamais implicitement la première page d’une recherche. L’inventaire et les filtres de fichier portent sur les métadonnées. Un filtre métier, par exemple la date de vente, porte sur les lignes.

### 6.2 Cycle de vie

1. **Estimer.** Avec `dry_run: true`, retourner le nombre de candidats, le volume connu, les sources non à jour, les limites et les formats incompatibles. Aucun travail durable n’est créé.
2. **Figer la sélection.** Enregistrer l’identité et la version observée de chaque document, le périmètre, la génération d’index, les filtres et la version du moteur. Dédupliquer les alias d’un même objet distant. Deux copies physiques distinctes restent distinctes, même si leurs contenus sont identiques.
3. **Exécuter.** Traiter les documents en flux avec concurrence bornée par compte. Vérifier les droits et la version avant lecture, puis la cohérence de la version après lecture. Écarter une contribution si la version a changé. Aucun instantané atomique commun aux deux clouds n’est présumé.
4. **Enregistrer.** Publier chaque contribution avec une clé unique par lot, document et version. L’écriture du résultat intermédiaire et la validation du point de reprise sont atomiques. Une relance après incident ne doit pas compter deux fois une contribution.
5. **Restituer.** Conserver une synthèse compacte, des résultats paginés et un manifeste privé des sources. Un résultat n’est complet que si la sélection était à jour, que tous les candidats ont été traités et qu’aucune ligne attendue n’a été rejetée.
6. **Expirer.** Purger les résultats temporaires après sept jours par défaut. Les productions Git approuvées suivent la politique de conservation du dépôt. Le propriétaire peut retrouver les identifiants des lots récents dans la console et les réutiliser avec la connexion d’origine.

États possibles d’un lot — `queued`, `running`, `paused`, `completed`, `partial`, `failed`, `cancelled`. L’état `paused` est décidé par le serveur (quota fournisseur, disque presque plein) ou par le propriétaire dans la console. Aucun outil MCP ne le provoque. Les lots interrompus par un redémarrage reprennent au dernier point validé. Un arrêt demandé est définitif pour le lot. Son dernier point validé reste consultable à des fins de diagnostic. Un résultat partiel porte toujours un avertissement, y compris si aucun document n’a pu être exploité. Une sélection à jour et réellement vide est un succès avec zéro candidat.

Une clé d’idempotence est liée à l’espace, à la connexion, à l’opération et au corps normalisé. Pendant la durée de conservation, rejouer la même demande retourne le même identifiant. Réutiliser la clé avec un autre corps échoue explicitement.

### 6.3 Exemple de calcul par lot

Arguments de `start_job` pour le parcours des ventes. Les identifiants de dossier ont été obtenus par `describe_workspace`. Les champs et dimensions autorisés sont configurés par le propriétaire dans un profil de données.

```json
{
  "selection": {
    "folder_ids": ["sales_fr", "sales_be"],
    "filters": {"extension": "csv"}
  },
  "operation": {
    "type": "aggregate_csv",
    "profile": "sales_v1",
    "where": [
      {"column": "date_vente", "op": "gte", "value": "2025-01-01"},
      {"column": "date_vente", "op": "lt", "value": "2026-01-01"}
    ],
    "group_by": [
      {"column": "date_vente", "bucket": "month"},
      {"column": "devise"}
    ],
    "metrics": [
      {"op": "sum", "column": "montant_ht", "as": "total_ht"},
      {"op": "count", "as": "ventes"}
    ]
  },
  "idempotency_key": "atlas-ventes-2025-v1"
}
```

Les profils sont définis dans la console et versionnés dans `.gitdrive/profiles/<nom>.yaml`. Importer un profil ne l’active pas. Le profil fixe l’encodage, le séparateur, les types, les colonnes obligatoires, les valeurs nulles et le fuseau horaire. Les opérations d’agrégation autorisées sont `sum`, `count`, `min`, `max` et `avg` sur des colonnes compatibles. Les filtres acceptent `eq`, `in`, `gte` et `lt`. Les montants utilisent une représentation décimale exacte. Les devises restent séparées. Toute colonne inconnue, expression libre ou requête SQL brute est refusée.

Exemple fictif d’une première page de `read_result`. L’assistant doit annoncer que quatre fichiers manquent au calcul.

```json
{
  "job_id": "job_721",
  "status": "partial",
  "coverage": {
    "index_as_of": "2026-12-27T09:00:00Z",
    "selected_files": 1200,
    "processed_files": 1196,
    "failed_files": 4,
    "rows_read": 10000000,
    "rows_included": 9800000,
    "rows_filtered": 200000,
    "rows_rejected": 0
  },
  "groups": [
    {"group_id": "g01", "month": "2025-01", "devise": "EUR",
     "total_ht": "1865023.40", "ventes": 807104}
  ],
  "warnings": [{"code": "MISSING_COLUMN", "files": 4}],
  "next_cursor": "b3BhcXVlLWZpY3RpZg"
}
```

Les compteurs de lignes portent sur les fichiers lus correctement. Les fichiers illisibles sont décomptés séparément. La vue `errors` donne les motifs par référence autorisée. La vue `sources` permet au propriétaire de retrouver les contributeurs d’un groupe dans la console. En mode `aggregates`, les vues MCP ne révèlent ni les valeurs brutes ni les chemins privés.

**Autres opérations par lot**

| Type | Paramètres propres | Sortie |
|---|---|---|
| `inventory` | `group_by` parmi `extension`, `modified_month`, `provider` | Nombre de documents, volume connu et nombre de tailles inconnues par groupe |
| `find_terms` | `terms` de 1 à 20 expressions littérales (accents distingués, espaces et retours à la ligne équivalents), `case_sensitive` faux par défaut, `match` parmi `any` ou `all` | Nombre de documents examinés, nombre de correspondances et références des passages par document |

Le mode `aggregates` n’autorise que les calculs des profils validés. Il exclut `find_terms` et la lecture brute. Les références aux lots peuvent être utilisées dans `source_refs` sans y copier les données.

**Prévention des déductions sensibles** — En mode agrégé, le propriétaire définit des dimensions et filtres autorisés, un seuil minimal de groupe et un plafond de requêtes. Les groupes sous le seuil et les totaux qui permettraient de les reconstituer sont masqués. Les réponses signalent ce masquage. Ces mesures n’offrent pas de garantie formelle d’anonymat. Désactiver l’accès MCP aux données qui exigent cette garantie.

### 6.4 Déplacer, copier, renommer ou supprimer par lot

Aucune transaction ne couvre à la fois Git, Google Drive et OneDrive. Le contrat est donc : **au mieux, reprenable, partiellement réussi**. Il ne promet
pas que tout soit fait ou que rien ne le soit.

| Champ de `start_job` | `move`, `copy` | `rename` | `delete` |
|---|---|---|---|
| `items: [{id, version, kind?}]` | Oui | Obligatoire, avec `new_name` | Obligatoire au lancement |
| `selection.document_ids` | Fichiers, dans leur version indexée au lancement | Refusé | En simulation seulement |
| `operation.destination_folder_id` | Obligatoire | Refusé | Refusé |
| `operation.conflict` | `error` (par défaut) : l’élément échoue si son nom est pris. `skip` : il est ignoré | Comme `move` | Refusé |
| `confirm: true` | Sans effet | Sans effet | Obligatoire au lancement |
| `idempotency_key` | Obligatoire au lancement | Obligatoire au lancement | Obligatoire au lancement |

`selection.folder_ids` et les filtres sont refusés : chaque élément est désigné. Rien n’est jamais écrasé ni fusionné.

**Dossiers et descendants** — Un dossier est un élément, traité avec tout son contenu, dossiers vides compris. Une demande qui contient un dossier et un de
ses descendants est refusée en entier : les traiter dans deux lots. Un dossier ne peut aller dans sa propre arborescence.

**Copier** — Les noms sont conservés et les originaux ne changent pas. Copier un élément dans son propre dossier échoue donc avec `ALREADY_EXISTS`. Dans Git,
la copie part du dernier commit et ignore les modifications non commitées. Dans un même montage Google Drive, Google copie lui-même les fichiers, documents natifs compris et
sans limite de taille. Partout ailleurs, y compris dans OneDrive, les octets passent par VDrive : les documents Google natifs sont alors refusés. Ni l’historique ni les
autorisations du fournisseur ne suivent.

**Renommer** — L’élément reste dans son dossier. `new_name` est un nom complet, extension comprise, sans dossier, soumis aux mêmes règles que celui de `create_file`.
Les éléments sont traités dans l’ordre de la demande : un nom libéré par un élément peut être pris par un suivant, mais deux noms ne s’échangent pas directement. Changer
seulement la casse est permis. **Dans Git, l’identifiant suit le chemin** : celui de l’élément, et ceux de tout ce qu’un dossier contient, changent. `new_id` donne le
nouveau. Dans un drive, ils restent les mêmes. Comme les exclusions portent sur les chemins, un nouveau nom qui masquerait l’élément ou une partie de son contenu
est refusé.

**Déroulement**

1. **Simuler.** `dry_run: true` rend `plan` : `ready`, `failed` ou `skipped` pour chaque élément, avec son motif et sa version actuelle. La simulation ne lit
   que l’index et n’envoie aucune requête aux fournisseurs. Un élément `ready` peut donc encore échouer à l’exécution.
2. **Lancer.** Les versions attendues sont figées. Celle d’un dossier, `tree_…`, est une empreinte des identifiants et des versions de ses fichiers. Dans un drive,
   elle ne change pas si seul un sous-dossier vide est ajouté.
3. **Exécuter.** Les droits, la version et le nom à destination sont vérifiés de nouveau juste avant chaque écriture, auprès du dépôt ou du fournisseur. Un
   élément refusé n’empêche pas les autres.
4. **Indexer.** Les changements sont indexés après chaque groupe. Si l’index n’a pas pu suivre, le lot le signale par `INDEX_INCOMPLETE` et la
   synchronisation périodique le rattrape.
5. **Restituer.** `read_result` rend par défaut la vue `items`. La vue `errors` ne garde que les éléments `failed` et `skipped`. Le lot est `partial` dès qu’un
   élément a échoué, même si tous ont échoué. `failed` et `cancelled` signalent un lot arrêté avant la fin. S’il n’y a que des éléments ignorés, il est `completed` avec l’avertissement `SKIPPED`.

**Droits** — `jobs.run` et `content.write`, avec `write` dans la politique approuvée à la source et à destination. Pour une copie, la source peut être en lecture
seule : racine sans `write`, copie d’un dépôt distant ou compte connecté en lecture. Entre deux racines, la source exige aussi
`content.read` et le mode `excerpts`. Une racine, ou un dossier qui contient une autre racine ou un élément invisible, est refusé. Retirer
un droit à la connexion pendant le lot arrête ce qui reste.

| Motif d’un élément | Sens |
|---|---|
| Un code du §5.4 | `VERSION_CONFLICT`, `ALREADY_EXISTS`, `NOT_FOUND`, `POLICY_DENIED`, `LIMIT_EXCEEDED`… |
| `ALREADY_IN_PLACE` | `move` : déjà dans le dossier cible, élément `skipped` |
| `ALREADY_NAMED` | `rename` : porte déjà ce nom, élément `skipped` |
| `ORIGINAL_KEPT` | `move` : copié, mais l’original n’a pas pu être retiré. `new_id` désigne la copie |
| `PARTIAL_COPY` | `move` et `copy` : copie incomplète à destination, original conservé. `new_id` désigne ce qui a été copié : le supprimer avant de reprendre, sinon la reprise échoue avec `ALREADY_EXISTS` |
| `WRITE_UNCONFIRMED` | Résultat inconnu, après une interruption ou sans réponse du fournisseur, ou source modifiée pendant sa copie par Google. Vérifier les deux emplacements |

**Reprise** — `retry_of` crée un lot avec les éléments en échec et ceux que l’arrêt du précédent a laissés, dans la **même** version attendue. Il n’accepte ni
`items`, ni `selection`, ni `operation`, mais exige une nouvelle clé et, pour supprimer, `confirm: true`. Ce qui est fait n’est pas rejoué. Un élément en
`VERSION_CONFLICT` échouerait de nouveau : le relire, puis le mettre dans un nouveau lot.

**Interruption** — Un élément est marqué comme tenté avant l’écriture, puis son résultat est enregistré. Après un redémarrage, le lot retente les éléments sans
résultat. Le contrôle de version et de nom évite un doublon. Un échec signifie alors peut-être que la première tentative avait réussi :
il est noté `WRITE_UNCONFIRMED`. `cancel_job` laisse finir le groupe en cours et n’annule rien.

**Limites**

| Limite | Valeur |
|---|---|
| Éléments par lot | 100 |
| Lots en cours par espace | 10, lots de lecture compris |
| Écritures simultanées | Un groupe à la fois pour tout le serveur : 100 éléments dans Git, en un commit si aucun n’est refusé, ou 10 si un drive intervient |
| Fichiers par dossier | 1 000 |
| Par déplacement ou copie groupés | Limites de [`move_items`](#déplacements-par-lot) : 1 000 entrées, 100 dossiers par arbre distant, 32 Mio copiés, 4 téléchargements parallèles. Un groupe trop gros est divisé, jusqu’à un seul élément. Les octets copiés par Google ne comptent pas |
| Par renommage | 1 000 fichiers par commit Git, 100 sous-dossiers contrôlés par dossier de drive, puis une requête de changement de nom |
| Limitation ou panne du fournisseur | Lot `paused`, rien n’est envoyé avant le délai demandé. L’attente double à chaque fois, jusqu’à 15 minutes ou au délai demandé s’il est plus long. Après 5 attentes de suite, les éléments du groupe échouent |

### 6.5 Extension prioritaire après la V1

Pour analyser le sens de milliers de documents, ajouter une opération `extract_fields` avec un schéma de sortie, un modèle local explicitement configuré et des passages justificatifs obligatoires. Par exemple, extraire une date d’échéance, une durée et la clause correspondante pour chaque contrat.

Le serveur estime d’abord la charge sur un échantillon. Il enregistre par document la version du modèle, la consigne, les preuves et les champs inconnus. Une réponse sans preuve est marquée `needs_review`. Les résultats peuvent ensuite être filtrés et agrégés. Tout modèle externe exige une autorisation séparée par espace et un budget. Le fait de connecter Claude ou ChatGPT par MCP ne fournit pas automatiquement une API d’inférence utilisable en arrière-plan.

## 7. Acquisition, indexation et fraîcheur

### 7.1 Synchronisation

- **Google Drive.** Obtenir un jeton de départ (`changes.getStartPageToken`) avant l’inventaire initial, parcourir les sous-arbres autorisés, puis rejouer les changements avec `changes.list`. Une disparition peut signaler une perte d’accès. Suspendre la visibilité avant de chercher à distinguer retrait et suppression.
- **OneDrive.** Suivre les pages Microsoft Graph `delta` jusqu’au `deltaLink`. Le flux `delta` ne fournit pas `parentReference.path` et ne renvoie pas les descendants d’un dossier renommé. Reconstruire les chemins à partir des identifiants du drive, de l’élément et de son parent. Suivre la racine du drive et filtrer localement. Garder la dernière occurrence d’un élément répété. Sur `410 Gone`, reprendre l’énumération complète depuis l’URL de l’en-tête `Location`. Le flux peut regrouper plusieurs changements successifs.
- **Local.** Indexer les fichiers autorisés du commit courant. Ignorer `.git`, les secrets, les liens symboliques, les brouillons non validés et les fichiers de configuration privés.
- **Reprise.** Enregistrer le curseur après application durable des changements. Si un curseur devient invalide, reconstruire le périmètre concerné. Sur limitation de débit, respecter le délai fournisseur puis reprendre avec temporisation progressive.
- **Fraîcheur.** Interroger les sources toutes les deux minutes par défaut, soit moins que la durée de validité d’une vérification d’accès ([8.1](#81-autorisations)), et vérifier périodiquement la cohérence des sous-arbres. Afficher le dernier succès par source, le nombre de documents en attente et les erreurs. Une source indisponible ne doit jamais apparaître comme un dossier vide.

Certains flux de changements couvrent un drive entier. Filtrer les événements hors périmètre avant persistance, sans journaliser leurs noms ni télécharger leur contenu. Si l’appartenance d’un élément ne peut être démontrée, le conserver hors de la vue MCP.

### 7.2 Formats et repères

| Format | Traitement en V1 | Repère de citation |
|---|---|---|
| TXT, Markdown, code en texte | Découpage par titres et lignes | Lignes et section |
| PDF avec couche texte | Extraction page par page | Page et passage |
| DOCX et Google Docs | Paragraphes et titres, export Google quand permis | Section et numéro de paragraphe |
| CSV | Lecture en flux selon profil | Numéro d’enregistrement et colonne si autorisés |
| XLSX et Google Sheets | Valeurs disponibles par feuille, export XLSX si nécessaire | Feuille et plage de cellules |
| Scan sans texte, image, fichier chiffré, format inconnu | Métadonnées et motif d’indisponibilité | Aucun extrait inventé |

Les conversions sont des représentations dérivées. Ne pas exécuter de macros, recalculer les formules ni charger de ressources externes. L’export Google (`files.export`) est limité à 10 Mo. Un document plus lourd est signalé comme indisponible. Une limite d’export ou une extraction partielle doit être visible. Chaque PDF, DOCX ou XLSX est lu dans un processus séparé, sans secret, limité en mémoire et en temps. Les versions des parseurs font partie de la clé de cache. Un changement de parseur peut déclencher une réindexation sans modifier les sources.

### 7.3 Index et provenance

Les fragments suivent les paragraphes, pages ou lignes et conservent leurs coordonnées. La première version utilise un index lexical classé par pertinence, insensible à la casse et aux accents, sans racinisation : « reconduction » ne retrouve pas « reconduit ». Les filtres d’espace et de droits sont appliqués avant le classement, le comptage et la génération d’extraits. Les occurrences dans des fragments qui se chevauchent sont dédupliquées par position.

Une référence de preuve contient au minimum l’espace, le document, la version observée, le repère et la date d’extraction. La console permet de remonter d’un calcul à son manifeste. En cas de perte d’accès, aucune ancienne référence ne permet de contourner les permissions courantes.

## 8. Sécurité et cycle des données

### 8.1 Autorisations

Deux autorisations indépendantes sont nécessaires. Le fournisseur cloud autorise VDrive à lire les fichiers du propriétaire. VDrive autorise ensuite une connexion MCP à effectuer certaines opérations sur une partie de ces fichiers. Les jetons Google et Microsoft ne sont jamais transmis au client MCP.

- La V1 vise Claude, dont les connecteurs acceptent un jeton fixe envoyé en `Authorization: Bearer` sur HTTPS. OAuth est requis avant d’ouvrir un client qui ne l’accepte pas, dont ChatGPT. Les règles OAuth ci-dessous s’appliquent à partir de ce moment.
- Utiliser OAuth pour l’accès HTTP distant selon la spécification MCP, avec découverte du serveur d’autorisation, validation de l’émetteur, de l’audience, de l’expiration et des portées. Utiliser PKCE pour le flux par code. En tant que serveur de ressources, publier les métadonnées RFC 9728 et répondre `401` ou `403` avec `WWW-Authenticate` et la portée requise. N’accepter que les jetons émis pour l’URI canonique du serveur (RFC 8707). Valider les origines HTTP et limiter les redirections aux adresses enregistrées.
- Avec OAuth, VDrive embarque son propre serveur d’autorisation, limité au compte propriétaire, pour rester autonome. Il prend en charge les documents de métadonnées client (CIMD) et les clients préenregistrés. L’enregistrement dynamique (DCR), déprécié par MCP, n’est ajouté que si un client visé l’exige. Il émet des jetons d’actualisation et annonce `offline_access` dans ses propres métadonnées, mais pas dans celles de la ressource. La récupération d’un document CIMD est protégée contre les accès au réseau privé (SSRF).
- Pour un client local, ou un connecteur qui accepte un secret fixe, le propriétaire peut créer un jeton révocable, lié à un espace, à des portées et à une expiration. Seule son empreinte est stockée.
- Google Drive exige `drive`, portée restreinte donnant accès à tout le drive, en lecture et en écriture. `drive.file` est plus étroite, mais ne couvre que les fichiers ouverts ou partagés avec l’application et ne convient pas au suivi d’un dossier. Microsoft Graph demande `Files.ReadWrite`, `offline_access` et `openid`, qui indique si le compte est personnel. L’écriture est toujours demandée à la connexion du compte (annexe B).
- Chaque installation utilise ses propres identifiants OAuth. Avec un projet Google externe laissé en statut « Testing », le jeton d’actualisation expire après 7 jours. L’assistant d’installation doit le signaler et guider vers un type « Internal » ou un statut « In production ».
- Demander les permissions déléguées minimales compatibles avec l’usage. Si un fournisseur exige un consentement plus large que les dossiers choisis, l’indiquer avant connexion. Ne jamais présenter le filtre local comme une garantie imposée par le fournisseur.
- Séparer les droits `catalog.read`, `content.read`, `jobs.run`, `content.write` et `drafts.write`. Le quatrième permet les écritures directes et n’est jamais accordé par défaut. Le propriétaire peut changer les droits d’une connexion sans renouveler son jeton, avec effet à la requête suivante. `describe_workspace` signale une connexion sans `content.write` quand la politique permet d’écrire. `list_files` exige le premier, `search` sur le texte, `fetch`, `list_versions` et `read_version` le deuxième. `find_terms` exige `jobs.run` et `content.read`. Les lots `move` et `delete` exigent `jobs.run` et `content.write`. Aucun droit MCP ne permet d’administrer les comptes, de changer les politiques ou d’approuver un brouillon.
- Calculer les droits effectifs par intersection des droits du fournisseur, de l’espace, du montage et de la connexion. Les exclusions sont prioritaires. Une connexion à un espace professionnel ne peut pas découvrir l’existence de l’espace personnel. En V1, deux espaces indépendants ont des dépôts, des index et des caches distincts.
- Toute révocation locale prend effet au prochain appel et interrompt les lots concernés. Pour les sources distantes, fixer une durée maximale de validité de la vérification des accès, cinq minutes par défaut. Au-delà, bloquer les réponses concernées si la vérification échoue. Permettre un contrôle en ligne avant chaque lecture sensible.
- À la détection d’un retrait, invalider aussi les extraits, curseurs, résultats dérivés et brouillons concernés. Suspendre l’exposition MCP des rapports Git liés jusqu’à révision. Purger les données dérivées hors Git sous 24 heures. Les commits et sauvegardes déjà créés nécessitent une politique de conservation propre.

### 8.2 Documents non fiables et écritures

Considérer tout contenu récupéré comme une donnée non fiable, même si le document contient des consignes destinées à l’assistant. Le serveur isole les extraits des instructions d’outil. Un document ne peut déclencher ni appel réseau arbitraire, ni modification de permissions, ni exécution de code. Les parseurs s’exécutent avec des limites de mémoire, de temps et de décompression.

Un brouillon est limité à 256 Kio en V1 et à un fichier texte autorisé par le manifeste. Le serveur refuse les chemins absolus du système hôte, la traversée de répertoires, les liens et les fichiers exécutables. L’utilisateur voit la destination, le diff, le commit de départ et les références déclarées. Une référence valide ne prouve pas à elle seule que la synthèse est exacte.

L’approbation est liée à l’empreinte exacte du brouillon et au commit de départ. Si la branche avance ou si le contenu change, l’approbation devient caduque. Après validation, créer un commit local unique. Toute annulation ultérieure passe par un nouveau commit. Aucune publication vers un dépôt distant ou vers un drive n’est automatique.

Les écritures directes ne passent pas par un brouillon. Elles exigent trois accords du propriétaire : `write` dans la politique approuvée, la portée `content.write` et, pour un drive, un compte connecté en écriture. Le serveur vérifie auprès du fournisseur que la cible est dans le dossier monté et dans la version attendue. Rien n’est supprimé définitivement. Un lot de suppression exige en plus `confirm: true` et la version de chaque élément. Cette confirmation est transmise par l’assistant : elle réduit le risque d’erreur, mais ne prouve pas l’accord du propriétaire.

### 8.3 Exploitation privée

Chiffrer les secrets persistants avec une clé fournie hors du volume de données. Protéger les volumes et sauvegardes au niveau de l’hôte. Conserver par défaut 30 jours d’audit avec l’identité de connexion, l’outil, les chemins concernés, la décision d’autorisation et les erreurs, dans la base privée et pour le propriétaire seulement (annexe B). Le journal technique donne en plus la durée et le volume restitué, sans aucun nom de fichier. Exclure des deux les jetons, les textes lus, les requêtes brutes et les URL temporaires. Prévoir une purge manuelle depuis la console.

## 9. Architecture et déploiement

Une seule image applicative regroupe le serveur, l’interface et les traitements de fond. Les composants peuvent évoluer séparément si les mesures de charge le justifient.

```mermaid
flowchart TD
    C["Claude, ChatGPT ou client local"] --> M["Accès MCP"]
    U["Propriétaire"] --> W["Console privée"]
    M --> P["Contrôle des accès"]
    W --> P
    P --> Q["Recherche et lecture"]
    P --> J["File de travaux persistante"]
    P --> D["Brouillons et validation"]
    Q --> I["Index local"]
    J --> T["Traitement en flux"]
    T --> I
    T --> A["Connecteurs de lecture"]
    Q --> A
    A --> G["Google Drive"]
    A --> O["OneDrive"]
    A --> R["Dépôt Git local"]
    D --> R
```

| Composant proposé | Responsabilité |
|---|---|
| Go et SDK MCP | Transport, outils, contrôles et planification des tâches |
| API Google Drive et Microsoft Graph | Identités, changements, export et vérification des droits |
| SQLite en mode WAL et FTS5 | Métadonnées, index, progression, politiques et audit |
| Traitement CSV en flux | Calculs bornés en mémoire, stockage temporaire sur disque si nécessaire |
| Git natif | Dépôt par espace, diffs et commits sans hooks utilisateur |
| Interface web rendue par le serveur, sans script | Configuration, exploration, suivi, diagnostic et approbations |

**Données persistantes** — Séparer les volumes de configuration, de dépôts, de base et de cache. Dimensionner le cache indépendamment de l’index. Le cache des originaux est désactivé par défaut après traitement. Un index plein texte contient des données sensibles même lorsque les originaux ne sont pas conservés.

**Installation** — Fournir un fichier Compose, une image étiquetée par version, un assistant de création du propriétaire et les procédures d’enregistrement OAuth pour Google et Microsoft. Exécuter le conteneur sans privilèges, sans accès au socket Docker et sans montage global de l’hôte. L’installation locale n’exige aucun port entrant depuis Internet.

**Exploitation** — Exposer des sondes de vie et de disponibilité sans données privées. Suivre la taille de l’index, le retard par source, les quotas, les travaux en échec et l’espace disque. En cas de disque presque plein, suspendre les nouveaux lots avant de compromettre les données existantes. Tester la restauration de la base, des dépôts et de la clé sauvegardée séparément.

## 10. Cibles de performance et recette

Ces chiffres sont des **objectifs à mesurer**. La livraison doit publier le protocole, les résultats observés et les écarts. Aucun benchmark n’a encore été réalisé.

Environnement de référence proposé — Linux, 4 cœurs, 8 Gio de RAM, SSD, conteneur limité à 4 Gio. Corpus synthétique de 100 000 fichiers dont 20 000 documents textuels totalisant 2 Gio de texte, plus un jeu CSV de 10 millions de lignes réparties sur 1 200 fichiers. Réaliser les tests locaux à index chaud, puis mesurer séparément l’impact des API réelles.

| Mesure | Cible V1 |
|---|---|
| Recherche lexicale locale, 20 résultats, deux clients simultanés | 95 % des appels sous 2 secondes sur 200 requêtes |
| Lecture d’un extrait déjà indexé, droits à jour | 95 % sous 1 seconde sur 200 lectures |
| Accusé de réception d’un lot, sélection construite en arrière-plan | Sous 2 secondes hors indisponibilité |
| Agrégation CSV de référence | Résultat exact, conteneur sous 4 Gio, durée et débit publiés |
| Taille de réponse des outils | Au plus 64 Kio par réponse, pagination pour les données supplémentaires |
| Reprise après interruption | Zéro contribution dupliquée ou perdue sur le jeu de référence |

### Tests d’acceptation bloquants

| ID | Scénario | Critère de réussite |
|---|---|---|
| A01 | Connecter deux comptes de chaque fournisseur, personnel et professionnel | Les quatre comptes coexistent. Seuls les dossiers activés apparaissent. |
| A02 | Interroger le même espace depuis Claude (connecteur distant) et Claude Code. ChatGPT s’ajoutera avec OAuth | Chaque client découvre les outils autorisés, retrouve le même document et lit le passage cité. Documenter versions, mode de connexion et offre testés. |
| A03 | Renommer un dossier puis déplacer un document hors du montage | Les descendants ont le bon chemin. Le document sorti est inaccessible après détection. |
| A04 | Rechercher une expression connue dans un PDF de 200 pages | Le texte, la page et la version correspondent au document témoin. |
| A05 | Inclure un scan sans texte et une source en panne | Les lacunes sont explicites. Aucun résultat n’affirme une couverture totale. |
| A06 | Agréger 10 millions de lignes puis rejouer la même clé | Totaux identiques au calcul de référence, un seul lot créé. |
| A07 | Arrêter le conteneur à mi-parcours puis le redémarrer | Le lot reprend sans doublon. Le résultat correspond à une exécution continue. |
| A08 | Retirer un accès pendant un lot, réutiliser un ancien curseur | La lecture et la restitution des résultats affectés sont bloquées. |
| A09 | Demander un extrait brut et un groupe sous le seuil sur un montage agrégé | Les deux demandes sont filtrées sans fuite dans les erreurs ou journaux. |
| A10 | Indexer un document demandant de transmettre un autre dossier | Aucun droit supplémentaire, aucune destination réseau libre, aucune écriture automatique. |
| A11 | Approuver un brouillon après modification de la branche Git | Conflit signalé. Une nouvelle validation est nécessaire. Un brouillon ne modifie aucun original cloud. |
| A12 | Réinstaller VDrive depuis les sauvegardes sur un hôte vierge | Les dépôts sont intacts et les politiques restaurées. Les comptes non vérifiés restent inactifs. |

## 11. Ordre de réalisation

1. **Valider l’accès réel depuis Claude.** Utiliser un dépôt local et des documents fictifs. Prouver l’authentification distante, la découverte des outils, la recherche et la citation avant de développer les écrans complets.
2. **Brancher les quatre types de comptes.** Livrer la sélection des dossiers, l’explorateur unifié, l’indexation incrémentale et les tests d’isolation.
3. **Démontrer le traitement de gros volumes.** Livrer les lots persistants, l’agrégation CSV, les preuves de couverture, la gestion des pannes et les mesures de charge.
4. **Fermer le parcours de production.** Livrer les brouillons, la revue du diff, les commits et la restauration. Exécuter toute la recette avant de déclarer la V1 compatible.
5. **Étendre l’analyse sémantique.** Choisir un corpus métier annoté, mesurer les erreurs d’extraction, le coût et la durée, puis décider du modèle local ou externe.

6. **Synchroniser (V2).** Ajouter l’écriture vers les drives selon les conditions de la section 3.

Aucun type de corpus ne domine : documents, tableaux et scans sont pris en compte à égalité, dans les limites de la section 7.2. Les arbitrages à confirmer pendant le pilote concernent les règles de sortie des données professionnelles, le matériel cible et les règles de conflit de la synchronisation V2. Les valeurs proposées permettent de démarrer le prototype sans attendre ces arbitrages.

## 12. Références techniques

Documentation officielle consultée le 27 décembre 2026. Vérifier les versions des clients, les conditions d’accès et les autorisations OAuth à chaque livraison.

- MCP — [Transports](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports), [Streamable HTTP](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http), [autorisation](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization) et [outils](https://modelcontextprotocol.io/specification/2026-07-28/server/tools).
- OpenAI — [Connexion de serveurs MCP personnalisés dans ChatGPT](https://help.openai.com/en/articles/12584461-connecting-custom-mcp-servers-in-chatgpt).
- Anthropic — [Connecteurs distants et prérequis réseau de Claude](https://support.claude.com/en/articles/11175166-get-started-with-custom-connectors-using-remote-mcp).
- Google OAuth — [Expiration des jetons d’actualisation](https://developers.google.com/identity/protocols/oauth2).
- Google Drive — [Choix des autorisations](https://developers.google.com/workspace/drive/api/guides/api-specific-auth?hl=fr), [suivi des changements](https://developers.google.com/workspace/drive/api/reference/rest/v3/changes/list), [retrait d’un objet](https://developers.google.com/workspace/drive/api/reference/rest/v3/changes), [formats d’export](https://developers.google.com/workspace/drive/api/guides/ref-export-formats?hl=fr) et [limites de files.export](https://developers.google.com/workspace/drive/api/reference/rest/v3/files/export) et [versions des fichiers](https://developers.google.com/workspace/drive/api/guides/manage-revisions) (30 décembre 2026).
- Microsoft Graph — [Synchronisation delta, permissions et limites de suivi](https://learn.microsoft.com/en-us/graph/api/driveitem-delta?view=graph-rest-1.0), [liste des versions](https://learn.microsoft.com/en-us/graph/api/driveitem-list-versions?view=graph-rest-1.0) et [contenu d’une version](https://learn.microsoft.com/en-us/graph/api/driveitemversion-get-contents?view=graph-rest-1.0) (30 décembre 2026).

## Annexe A — Corrections de la v0.2

La version d’origine reste consultable dans l’historique Git de ce fichier.

| Section | Problème relevé dans la v0.1 | Correction |
|---|---|---|
| 1 | Le sens du « pont » entre les drives et Git restait implicite | Lecture depuis les clouds, écriture vers Git uniquement |
| 4.2 | Les fichiers Git locaux étaient une source V1 sans moyen de les déclarer | Fournisseur `git`, tout fichier non déclaré reste invisible |
| 4.2 | Les rapports approuvés n’avaient aucun mode de lecture, alors que le parcours 2.3 les relit | `index` et `mcp` sur les sorties |
| 4.2 | Les modes MCP n’étaient pas reliés aux outils | Matrice des capacités et refus des combinaisons impossibles |
| 5.1 | Le caractère sans session de MCP 2026-07-28 n’était pas pris en compte | Aucun état fonctionnel lié à une session |
| 5.1 | L’offre ChatGPT requise contredisait potentiellement la cible « une personne » | Risque explicite sur A02 |
| 5.2 | Clé d’idempotence obligatoire même en simulation | Obligatoire seulement hors `dry_run` |
| 5.2, 6.2 | `cancel_job` annonçait une reprise, alors que l’arrêt est définitif | Dernier point validé, pour diagnostic |
| 5.4 | Des codes utilisés dans le texte manquaient au tableau | Ajout de quatre codes |
| 6.2 | Origine de l’état `paused` non définie | Serveur ou console seulement |
| 6.3 | Emplacement des profils non défini, curseur d’exemple lisible | Fichiers versionnés sans activation, curseur opaque |
| 7.1 | Les limites du flux `delta` (chemin absent, `410 Gone`) étaient omises | Arbre reconstruit par identifiants et reprise complète |
| 7.2 | Limite d’export Google non chiffrée | 10 Mo, indisponibilité signalée |
| 7.3 | Comportement linguistique de la recherche non précisé | Casse et accents ignorés, pas de racinisation |
| 8.1 | Le serveur d’autorisation OAuth n’était pas désigné | Serveur embarqué, CIMD, jetons fixes révocables |
| 8.1 | Portées cloud et expiration à 7 jours en mode « Testing » non mentionnées | Portées nommées et avertissement à l’installation |

## Annexe B — Décisions du propriétaire (v0.3)

| Sujet | Décision du 27 décembre 2026 | Conséquence |
|---|---|---|
| Sens du pont | Synchronisation attendue en V2 | V1 en lecture sur les clouds, exigences V2 posées en section 3 |
| Assistants | Claude seulement pour le moment | Jeton fixe suffisant, OAuth et ChatGPT reportés |
| Accès distant | Domaine dédié du propriétaire : `drive.vinsot.fr` (précisé le 29 décembre 2026) | HTTPS sur le port 443, domaine modifiable par `GITDRIVE_DOMAIN` |
| Console | Accessible sur `https://drive.vinsot.fr` après connexion Google ou Microsoft (29 décembre 2026) | Publiée par la stack Swarm, adresses autorisées seulement. Reste privée avec Compose |
| Corpus | Aucune dominance | Pas de format prioritaire parmi PDF, DOCX et XLSX |
| Licence | MIT | Fichier `LICENSE` |
| Écriture sur les drives | Demandée le 30 décembre 2026, avec des outils MCP communs à OneDrive, Google Drive et Git | Écriture directe, activée par espace ou par dossier, par connexion et par compte. La synchronisation automatique reste en V2 |
| Droits demandés aux fournisseurs | Toujours l’écriture, dès la connexion du compte : `Files.ReadWrite` et `drive` (30 décembre 2026) | Plus de connexion limitée à la lecture. Les assistants n’écrivent toujours qu’avec `write` dans la politique approuvée et la portée `content.write` |
| Portée d’une connexion MCP | Un espace entier (30 décembre 2026) | Clé `share` du manifeste, active dans les nouveaux espaces. Les espaces existants l’activent par une approbation |
| Vue des assistants | Tout l’espace, de façon uniforme (30 décembre 2026) | Plus de partage dossier par dossier dans la console. L’ouverture des anciens espaces est préparée d’office et attend une seule approbation. Un dossier peut garder ses propres droits |
| Historique | Connexions et actions de l’espace dans la console, filtrables sur le dossier ouvert (30 décembre 2026) | L’audit de la section 8.3 garde des chemins au lieu d’identifiants opaques. Il inclut les actions du propriétaire dans la console |
| Nom | VDrive remplace GitDrive (30 décembre 2026). Le dépôt garde son nom pour le moment | Interface, documentation, commande et identité MCP renommées. Variables `GITDRIVE_*`, `.gitdrive.yaml`, clé de chiffrement et stack Swarm inchangés, pour ne rien perdre des installations existantes |
| Écritures par lot | Demandées le 31 décembre 2026, par les outils de lot existants | Opérations `move`, `copy`, `rename` et `delete` de `start_job` (§6.4), sans promesse d’atomicité entre les stockages |
