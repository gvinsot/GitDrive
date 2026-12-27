# Plan de réalisation

Ce plan détaille la section 11 des [spécifications](SPECIFICATIONS.md). Un lot n'est terminé que si ses critères
de sortie sont vérifiés. État au 27 décembre 2026.

## Choix techniques

| Sujet | Choix | Raison |
|---|---|---|
| Langage | Go 1.27 | Proposé par la spécification, binaire unique |
| MCP | SDK Go officiel 1.9, HTTP sans état | Révision 2026-07-28 et antérieures |
| Base | SQLite WAL et FTS5, `modernc.org/sqlite` | Sans CGO. Un fichier d'index par espace |
| Git | Exécutable natif, contenu commité seulement | Ni lien symbolique de l'hôte, ni brouillon exposé |
| Politique | Copie du manifeste approuvée, en base privée | Un commit ne peut pas élargir les droits |
| Curseurs | Signés (HMAC), clé en mémoire | Liés à la requête, à la connexion et à l'index. Un redémarrage les expire |

## Lots

### Lot 1 — Socle local et MCP (en cours)

**1a. Lecture d'un dépôt local**

- [x] Manifeste strict : clés inconnues, chevauchements et combinaisons impossibles refusés
- [x] Index incrémental du commit courant, fragments avec section et lignes
- [x] `describe_workspace`, `list_files`, `search`, `fetch`, limites et erreurs métier
- [x] Modes `off`, `metadata`, `aggregates`, `excerpts` et exclusions appliqués côté serveur
- [x] Connexions révocables par jeton, liées à un espace et à des portées
- [x] Validation de l'origine, sondes, journal d'appels sans contenu
- [x] Dockerfile et Compose écrits
- [ ] Image construite et essayée (pas de démon Docker dans l'environnement de développement initial)
- [ ] Intégration continue : copier [ci/github-actions.yml](ci/github-actions.yml) dans `.github/workflows/`, ce qui exige la portée `workflow`

**1b. Accès réel depuis les deux assistants**

- [ ] Serveur d'autorisation OAuth embarqué : compte propriétaire, PKCE, CIMD, métadonnées RFC 9728 et RFC 8414, jetons d'actualisation
- [ ] Réponse `403 insufficient_scope` avec la portée requise
- [ ] Essai documenté depuis Claude et ChatGPT à travers HTTPS

*Sortie : A02 sur le dépôt local. Nécessite une URL publique et un espace ChatGPT éligible.*

### Lot 2 — Google Drive et OneDrive

- [ ] Interface de connecteur commune : inventaire, changements, lecture, contrôle d'accès
- [ ] Secrets chiffrés avec une clé hors volume de données
- [ ] Google : OAuth, `changes.list`, exports bornés à 10 Mo
- [ ] Microsoft Graph : OAuth, `delta` sur la racine, arbre reconstruit par identifiants, `410 Gone`
- [ ] Extraction PDF, DOCX, XLSX et formats Google, en processus limité
- [ ] Expiration de la vérification d'accès à 5 minutes, purge des dérivés
- [ ] Console web : comptes, sélection des dossiers, explorateur, simulation d'une connexion

*Sortie : A01, A03, A04, A05, A08 (lecture), A10. Nécessite des identifiants OAuth et quatre comptes de test.*

### Lot 3 — Traitements volumineux

- [ ] File persistante, sélection figée, reprise, idempotence, `dry_run`
- [ ] `inventory`, `find_terms`, puis `aggregate_csv` avec profils et décimaux exacts
- [ ] Seuil de groupe, plafond de requêtes, vues `errors` et `sources`
- [ ] Jeu de charge et mesures de la section 10

*Sortie : A06, A07, A08 (lots), A09.*

### Lot 4 — Production et exploitation

- [ ] `propose_change`, `get_change`, revue du diff, approbation liée à l'empreinte
- [ ] Audit en base avec conservation de 30 jours et purge
- [ ] Sauvegarde, restauration, seuil d'espace disque
- [ ] Recette complète et publication d'une image versionnée

*Sortie : A11, A12, puis toute la recette.*

### Lot 5 — Analyse sémantique

- [ ] Corpus annoté, mesure des erreurs, puis choix du modèle pour `extract_fields`

## Limites connues du lot 1a

- La recherche exige tous les termes dans un même passage d'environ 1 500 caractères, sans racinisation.
- L'identité d'un document Git est son chemin : un renommage crée un nouvel identifiant.
- Seule la version courante est lisible. Une version citée devenue ancienne renvoie `VERSION_UNAVAILABLE`.
- `describe_workspace` ne renvoie ni profils ni quotas. Les filtres portent sur l'extension et la date, pas encore sur le type.
- Le journal d'appels sort sur la sortie standard. Sa conservation dépend de l'hôte.
- Aucune mesure de performance n'a été réalisée.

## Décisions attendues du propriétaire

1. **Sens du pont.** La spécification exclut l'écriture vers les drives. À confirmer, car l'objectif « faire le pont » pourrait aussi désigner une synchronisation.
2. **ChatGPT.** Une offre Business, Enterprise ou Edu est-elle disponible pour les essais ?
3. **Accès distant.** Quel nom de domaine et quel proxy HTTPS ou tunnel utiliser ?
4. **Corpus dominant.** Documents, scans ou tableaux : l'ordre des extracteurs du lot 2 en dépend.
5. **Licence** du dépôt, non définie.
