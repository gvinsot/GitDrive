# Déployer avec PulsarCD

`devops/docker-compose.swarm.yml` décrit la stack Docker Swarm, selon le
[guide des projets PulsarCD](https://github.com/gvinsot/PulsarCD/blob/main/docs/PROMPT_PROJECTS.md). Traefik fournit
HTTPS et le pare-feu applicatif (`global@file`) : `compose.remote.yaml` et Caddy ne servent pas ici.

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

Les variables `_CLIENT_SECRET` deviennent des secrets Docker, que GitDrive lit dans `/run/secrets`. Un secret existant n'est
pas mis à jour : pour le remplacer, le supprimer du cluster depuis PulsarCD, puis redéployer.

Si le bouton de connexion n'apparaît pas, la page `/login` et le journal de démarrage (`console sign-in unavailable`) nomment
les réglages que le conteneur n'a pas reçus. Corriger leur nom ou leur valeur dans `devops/.env`, puis redéployer.

## Administrer

`https://TRAEFIK_HOST` ouvre la [console](CONSOLE.md), `/mcp` sert les assistants. Tant que l'étape 3 n'est pas faite, la
console s'ouvre avec la clé donnée par `gitdrive console key`. Tout peut aussi se faire en ligne de commande, sur le nœud choisi. `gitdrive` est ici le nom de la stack :

```sh
c=$(docker ps -q -f label=com.docker.swarm.service.name=gitdrive_gitdrive)
docker exec "$c" gitdrive console key
docker exec "$c" gitdrive workspace init atlas
docker exec -it "$c" gitdrive account add google perso
docker exec -it -w /data/repos/atlas "$c" vi .gitdrive.yaml
docker exec -w /data/repos/atlas "$c" git -c user.name=proprietaire -c user.email=proprietaire@localhost \
  commit -m "Droits" .gitdrive.yaml
docker exec "$c" gitdrive workspace approve atlas
docker exec "$c" gitdrive token create -workspace atlas -name claude
```

## Sauvegarder

Trois volumes, sur ce nœud : `gitdrive_gitdrive-db`, `gitdrive_gitdrive-repos` et `gitdrive_gitdrive-keys`. Garder le
dernier, qui contient la clé de chiffrement des comptes, à part des deux autres.

La QA et les aperçus ont leurs propres volumes, donc aucune donnée de production.
Ne pas définir `DEPLOY_HEALTHCHECK_PATH` : les sondes ne sont pas publiques. PulsarCD suit l'état du conteneur.
