# Utiliser la console

La console est l'interface privée du propriétaire. Elle écoute sur son propre port, <http://127.0.0.1:8081>, et
n'est jamais publiée avec `/mcp`. **Ne pas l'exposer sur Internet.**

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

## Exposer un dossier

1. **Connecter un compte** depuis l'accueil. Les applications OAuth doivent exister, voir [CONNECTEURS.md](CONNECTEURS.md).
2. **Parcourir** le compte et choisir « Monter ce dossier ».
3. Régler les exclusions et **actualiser l'aperçu** : il liste ce qui sera inclus, sans rien enregistrer.
4. **Ajouter au manifeste.** Un nouveau montage est invisible par défaut (`off`).
5. Relire les changements, puis **approuver**. Sans approbation, rien ne change.

Chaque modification est un commit de `.gitdrive.yaml` dans le dépôt de l'espace. La console refuse d'écrire si ce
fichier contient des changements non commités, et n'inclut jamais vos autres fichiers. Si le manifeste change après son
affichage, l'approbation est refusée et la relecture recommence.

## Vérifier ce que voit un assistant

« Explorer et simuler une connexion » montre les réponses des outils MCP pour la connexion choisie : dossiers, noms,
recherche et textes. Les connexions fictives servent à vérifier un réglage avant de créer un jeton.
