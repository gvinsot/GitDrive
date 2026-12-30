---
name: add-mcp-tool
description: Procédure pour ajouter ou modifier un outil MCP de GitDrive (contrat, droits, limites, tests, documentation). À utiliser pour propose_change, get_change, une nouvelle opération par lot et tout changement d'entrée ou de sortie d'un outil existant.
---

# Ajouter ou modifier un outil MCP

1. **Contrat.** Lire `docs/SPECIFICATIONS.md` §5.2 à §5.4 (et §6 pour les lots, §8 pour les droits). Les noms d'outils et de champs
   sont stables : ne pas renommer un champ publié.
2. **Service**, dans `internal/service`. Prendre `List` comme modèle :
   - types `XxxRequest` et résultat, avec les étiquettes `json` et `jsonschema` : le schéma en est déduit ;
   - `s.begin(ctx, conn)`, puis `defer ss.close()` ;
   - droits par `ss.roots`, `ss.available(root)` et `ss.textAllowed(root)`. Objet hors périmètre : `errNotFound` ;
   - bornes par `checkLimit` et `fits`, pagination par `fingerprint`, `offset` et `nextCursor` ;
   - historique du propriétaire : `touch(ctx, chemin)` dès qu'un identifiant est résolu dans le périmètre, avant tout refus. Jamais la requête ni
     un texte ;
   - échecs métier par `fail(Code…, "message en français")`. Toute autre erreur devient `INTERNAL`.
3. **Déclaration** avec `addTool` dans `mcpServer` (`internal/server/server.go`), sous la portée requise. La description
   s'adresse à l'assistant : dire quand appeler l'outil et comment poursuivre.
   `addTool` marque l'outil en lecture seule et idempotent : ajouter `creates`, `replaces` ou `stops` pour un outil qui a des effets.
   Un outil qui modifie des fichiers vaut pour Git et pour les drives : partir de `internal/service/write.go`.
   Une nouvelle portée s'ajoute à `control.Scopes` ; `control.DefaultScopes` ne contient que celles qui ne modifient rien.
   Ajouter le nom de l'outil en français à `actions` (`internal/console/activity.go`).
4. **Tests** dans `internal/server`, par le protocole avec `setup`, `connect` et `call`. Couvrir au moins :
   le cas nominal, une portée manquante (`TestScopes`), les racines `off`, `metadata` et `aggregates` (`TestIsolationBetweenModes`),
   les exclusions, la pagination et les arguments invalides.
5. **Essai réel** : `scripts/dev.sh start`, puis `scripts/dev.sh call OUTIL '{…}'`.
6. **Documentation** : tableau des outils du README, `docs/PLAN.md`, et la spécification si le contrat change.
7. `scripts/check.sh`.
