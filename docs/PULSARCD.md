# Déployer avec PulsarCD

`devops/docker-compose.swarm.yml` décrit la stack Docker Swarm, selon le
[guide des projets PulsarCD](https://github.com/gvinsot/PulsarCD/blob/main/docs/PROMPT_PROJECTS.md). Traefik fournit
HTTPS et le pare-feu applicatif (`global@file`) : `compose.remote.yaml` et Caddy ne servent pas ici.

VDrive s'appelait GitDrive. La stack, son service, son image, ses volumes et ses variables gardent ce nom, comme le dépôt : un volume renommé serait
vide, et les valeurs saisies dans PulsarCD ne seraient plus lues. Le changement de nom ne demande donc aucune action.

## Préparer

1. Faire pointer le DNS du domaine vers l'edge du cluster.
2. Créer `devops/.env` à partir de `devops/.env.example`, ou le saisir dans l'éditeur de PulsarCD. Deux valeurs sont
   obligatoires, sinon la construction et le déploiement échouent :
   - `TRAEFIK_HOST` : le nom public ;
   - `GITDRIVE_NODE_HOSTNAME` : le nœud qui porte les volumes. En changer ne déplace pas les données.
3. Pour se connecter à la console avec Google ou Microsoft, renseigner aussi :
   - `GITDRIVE_OWNER_EMAILS` : vos adresses, séparées par des virgules ;
   - `GITDRIVE_GOOGLE_CLIENT_ID` et `GITDRIVE_GOOGLE_CLIENT_SECRET`, ou `GITDRIVE_MICROSOFT_CLIENT_ID` et
     `GITDRIVE_MICROSOFT_CLIENT_SECRET`. Les applications sont de type web, avec l'adresse de retour
     `https://TRAEFIK_HOST/oauth/callback` : voir [CONNECTEURS.md](CONNECTEURS.md).
4. Construire puis déployer depuis PulsarCD.

Les variables `_CLIENT_SECRET` deviennent des secrets Docker, que VDrive lit dans `/run/secrets`. Un secret existant n'est
pas mis à jour : pour le remplacer, le supprimer du cluster depuis PulsarCD, puis redéployer.

Si le bouton de connexion n'apparaît pas, la page `/login` et le journal de démarrage (`console sign-in unavailable`) nomment
les réglages que le conteneur n'a pas reçus. Corriger leur nom ou leur valeur dans `devops/.env`, puis redéployer.

## Tests avant déploiement

Entre la construction et le déploiement, PulsarCD lance le service `test` de la stack : l'étape `test` du Dockerfile, qui exécute
`scripts/check.sh` (format, modules, vet et tests, PDF compris) sur la version étiquetée. Un échec arrête la mise en production.

- Garder le nom `test` : sans ce service, PulsarCD saute les tests et affiche quand même un succès.
- Ce service ne reçoit ni réglage, ni secret, ni volume. Il apparaît dans la stack avec 0 instance, ce qui est normal.
- Avec un démon Docker, le même essai se lance par `docker build --target test -t vdrive:test . && docker run --rm vdrive:test`.

## Administrer

`https://TRAEFIK_HOST` ouvre la [console](CONSOLE.md), `/mcp` sert les assistants. Tant que l'étape 3 n'est pas faite, la
console s'ouvre avec la clé donnée par `vdrive console key`. Tout peut aussi se faire en ligne de commande, sur le nœud choisi. `gitdrive` est ici
le nom de la stack, et `vdrive` la commande :

```sh
c=$(docker ps -q -f label=com.docker.swarm.service.name=gitdrive_gitdrive)
docker exec "$c" vdrive console key
docker exec "$c" vdrive workspace init atlas
docker exec -it "$c" vdrive account add google perso
docker exec -it -w /data/repos/atlas "$c" vi .gitdrive.yaml
docker exec -w /data/repos/atlas "$c" git -c user.name=proprietaire -c user.email=proprietaire@localhost \
  commit -m "Droits" .gitdrive.yaml
docker exec "$c" vdrive workspace approve atlas
docker exec "$c" vdrive token create -workspace atlas -name claude
```

## Sauvegarder

Trois volumes, sur ce nœud : `gitdrive_gitdrive-db`, `gitdrive_gitdrive-repos` et `gitdrive_gitdrive-keys`. Garder le
dernier, qui contient la clé de chiffrement des comptes, à part des deux autres.

La QA et les aperçus ont leurs propres volumes, donc aucune donnée de production.
Ne pas définir `DEPLOY_HEALTHCHECK_PATH` : les sondes ne sont pas publiques. PulsarCD suit l'état du conteneur.
