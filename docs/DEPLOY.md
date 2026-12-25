# Run it on your server

This guide puts the hub and the agent on one Linux server with Docker, and gets you to the page from your phone. It takes about 15 minutes. You run every command on the server, unless it says otherwise.

The setup script installs `v0.1.1`, and the commands by hand install `v0.1.0`. Wherever this guide shows the address `logs.example.com`, put your own. CI follows this guide on a clean Linux machine for every change, except the blocks under a note that says "not in CI".

## What you get

```
 internet ──HTTPS──► your tunnel or proxy ──► 127.0.0.1:7071 ─► hub ◄─encrypted─ agent ─► Docker socket
                                              (this server only)  │                │
                                                               its store        its key
```

- The **agent** reads the logs of every container on the server and sends them to the hub.
- The **hub** stores them and serves the page. It listens on the server itself only, so something in front of it has to bring the page to the internet, with HTTPS.

**Before you start, know this:**

- **The agent has root on your server.** It needs the Docker socket, and whoever can use that socket can control the whole server. Mounting it read-only (`:ro`) does not change that. Guard `compose.yaml` and `.env` as you would guard the root password: whoever can change them can do the same.
- **Logs can hold secrets that your apps print.** From now on they are in the hub's store too.
- **At its first start the agent reads every old line that Docker still has,** of every container, stopped ones too. On a busy server that takes a while and some processor time. The store stays under 5 GiB (you can change that), but lines older than 30 days are deleted again within the hour.

## What you need

- A Linux server, Intel/AMD or ARM, with Docker Engine 28 or newer. In older versions, other machines on the same local network could reach ports that are published for the server only ([Docker's documentation](https://docs.docker.com/engine/network/port-publishing/)).
- The Compose plugin, version 2 or newer.
- A user that may run `docker`, and `sudo`. If you are logged in as root, leave out the word `sudo` everywhere.
- A name for the page, such as `logs.example.com`, and a tunnel or reverse proxy that can serve it over HTTPS.

Check the versions:

<!-- step: versions -->
```bash
docker version --format '{{.Server.Version}}'
docker compose version
```

## Install

A script does the whole install. Download it, read it, and run it on the server:

<!-- step: setup-fetch -->
```bash
curl -fsSL -o setup.sh https://raw.githubusercontent.com/samred-adebayo/logs-aggregator/v0.1.1/deploy/setup.sh
```

<!-- not in CI: it waits for a person -->
```bash
less setup.sh
```

<!-- step: setup -->
```bash
sh setup.sh
```

It installs `v0.1.1` in `~/logs-aggregator`; for another folder, give it as an argument: `sh setup.sh ~/apps/logs`. It does the steps of [Install by hand](#install-by-hand):

- **It asks for one thing, the page's password,** twice, at least 12 characters. Nothing shows while you type. Use one that a password manager made: whoever has it can read all your logs. So the first run needs a terminal.
- **It uses `sudo` for two things:** making the folder `secrets/hub`, which belongs to user number 65532, and looking whether a password is saved in it. It says so first. `sudo` may ask for your own password.
- **It stops at the first step that fails,** names it and says what to do. You can run it again, as often as you like: your `compose.yaml`, your `.env`, the password, the store and the agent's key stay as they are. A later run needs no terminal.
- It does not update. With another version in `.env` it stops: see [Update](#update).

Run all later commands of this guide in the folder. Then go on with [Reach the page from outside](#reach-the-page-from-outside).

## Install by hand

The same as the script, one command at a time, with any version.

### 1. Make a folder and fetch the two files

<!-- step: fetch -->
```bash
mkdir -p ~/logs-aggregator
cd ~/logs-aggregator
curl -fsSL -o compose.yaml https://raw.githubusercontent.com/samred-adebayo/logs-aggregator/v0.1.0/deploy/compose.yaml
[ -e .env ] || curl -fsSL -o .env https://raw.githubusercontent.com/samred-adebayo/logs-aggregator/v0.1.0/deploy/.env.example
```

`compose.yaml` says how the two programs run. `.env` holds your settings. Run all later commands in this folder: Docker finds both files there. Running these commands again keeps your `.env`, with your settings, and fetches `compose.yaml` anew.

### 2. Choose the version

<!-- step: version -->
```bash
sed -i.old 's/^LOGS_AGGREGATOR_VERSION=.*/LOGS_AGGREGATOR_VERSION=v0.1.0/' .env
```

The versions are the [tags of the repository](https://github.com/samred-adebayo/logs-aggregator/tags). The size limit of the store is in `.env` too.

### 3. Make the folders for the secrets

<!-- step: folders -->
```bash
mkdir -m 700 secrets secrets/agent
sudo install -d -m 700 -o 65532 -g 65532 secrets/hub
```

The second command makes a folder that belongs to user number 65532. The hub runs as that user, which has no rights on your server, and only it (and root) can open the folder. That is why it needs `sudo`.

### 4. Download the images

<!-- step: pull -->
```bash
docker compose pull
```

If this says `denied` or `unauthorized`, the images are still private: see [the first release](#for-the-owner-of-the-repository-the-first-release).

### 5. Set the page's password

<!-- step: password -->
```bash
docker compose run --rm --no-deps hub password -password-file /secrets/login
```

It asks for a password twice, at least 12 characters. Nothing shows while you type. Use one that a password manager made: whoever has it can read all your logs. Only a hash of it is saved, in `secrets/hub/login`.

### 6. Start the hub

<!-- step: hub -->
```bash
docker compose up -d hub
docker compose logs hub
```

The log must have these three lines. If it is still empty, run the second command again.

```
hub: listening on [::]:7070
hub: web page on http://[::]:7071
hub: login is on: the page asks for the password in /secrets/login
```

`[::]` means every address inside the container. From the server only `127.0.0.1:7071` is open.

If the first command fails with `port is already allocated` or `address already in use`, something else listens on port 7071. Stop it, then remove the hub's container and start it again:

<!-- step: hub-port-taken -->
```bash
docker compose rm -sf hub
docker compose up -d hub
docker compose logs hub
```

Remove it first: Docker 29 would otherwise start the same container without a network, and the page would not answer.

### 7. Let the agent in

<!-- step: token -->
```bash
(umask 077; docker compose exec -T hub hub token -tls-file hub.pem > secrets/agent/token)
```

This makes a token that works **once, within one hour**, and saves it in a file that only you can read. The word `hub` is there twice because the first one names the container and the second one the program in it.

<!-- step: agent -->
```bash
docker compose up -d
docker compose logs hub
```

The hub's log now says `hub: enrolled agent for host "<your server's name>"`. The agent has swapped the token for a key of its own, so you can delete the token:

<!-- step: token-gone -->
```bash
rm secrets/agent/token
```

Does the log not say so? See [the agent does not get in](#the-agent-does-not-get-in).

### 8. Check it

<!-- step: check -->
```bash
docker compose ps
docker compose exec hub hub query -container logs-aggregator-hub-1 -n 5
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:7071/api/containers
```

Both services must be `Up`. The second command shows lines the hub has stored, here its own. Give it the name of one of your containers to see that one. The last command must print `401`: without the password there are no logs.

## Reach the page from outside

Whatever you use must do four things:

1. Serve the page over **HTTPS**, and send visitors of `http://` there. The page refuses to send your password over plain HTTP.
2. Pass on the **`Host`** header unchanged. The hub refuses a login when it differs from the address in the browser.
3. Pass on a long answer **as it comes**, without collecting or compressing it, and allow **more than 15 seconds of silence** in it. `/api/live`, which shows new lines as they arrive, never ends; the hub sends a sign of life every 15 seconds.
4. Run on the server itself, so that it reaches `http://127.0.0.1:7071`. If yours runs in a container, see [below](#when-your-proxy-runs-in-a-container).

Never publish port 7071 itself, by changing `127.0.0.1:7071` in `compose.yaml`.

### Example: a reverse proxy (Caddy)

For a server whose ports 80 and 443 are open, and a name that points to it. This is the whole `Caddyfile`:

```
logs.example.com {
	header Strict-Transport-Security max-age=31536000
	reverse_proxy 127.0.0.1:7071
}
```

Caddy gets the certificate, sends `http://` to `https://`, keeps `Host`, and passes on live lines at once ([documentation](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy)). The `header` line tells browsers to use only HTTPS for this name, for a year. Don't add `encode`: it compresses answers.

With another proxy, look up the four points above in its manual. Some, such as nginx, replace `Host` unless you tell them not to.

### Example: Cloudflare Tunnel

For a server without open ports. You need a domain at Cloudflare, and `cloudflared` running on the server. Find out first whether yours runs in a container: then `docker ps` lists it.

1. In the dashboard go to **Networking** > **Tunnels** and open your tunnel, or make one.
2. Under **Routes** choose **Add route**, then **Published application**. The hostname is `logs.example.com`, and the service URL is `http://127.0.0.1:7071`. If `cloudflared` runs in a container, do [this](#when-your-proxy-runs-in-a-container) first, and the service URL is `http://hub:7071`.
3. Leave the setting for the HTTP Host header empty. Then `Host` is not replaced.
4. For the domain, under **SSL/TLS** > **Edge Certificates**, turn on **Always Use HTTPS**. **Enable HSTS** is there too. Both count for the whole domain and not only for this name, so first make sure that everything on it works over HTTPS.

Cloudflare ends an answer after [125 seconds of silence](https://developers.cloudflare.com/fundamentals/reference/connection-limits/), which is far more than 15. It passes `text/event-stream` answers, which is what `/api/live` sends, on without holding them back ([troubleshooting](https://developers.cloudflare.com/cloudflare-one/troubleshooting/tunnel/)). Still test it from outside (the last step below).

### When your proxy runs in a container

`127.0.0.1` is then the proxy's own container. Put the proxy in the hub's network instead, and let it connect to `http://hub:7071`. Start the hub first, because that makes the network. Then add this to the proxy's compose file, and keep what its service already has:

```yaml
services:
  your-proxy:
    networks:
      - default
      - logs-aggregator_link
networks:
  logs-aggregator_link:
    external: true
```

Then run `docker compose up -d your-proxy` in the proxy's folder, with the name of its service. This replaces its container, so everything behind that proxy is away for a few seconds.

Its container can then also reach the port for agents, which lets nobody in without a key or a token.

### Check it from outside

Run this on **another** machine, not on the server.

<!-- not in CI: it needs a real name and a real proxy -->
```bash
curl -sI http://logs.example.com | grep -iE '^(HTTP|location)'
curl -s -o /dev/null -w '%{http_code}\n' https://logs.example.com/api/containers
curl -sI https://logs.example.com | grep -i strict-transport-security
curl -m 5 http://YOUR-SERVERS-IP:7071
```

- The first shows a `301` or `308`, and a `location` that starts with `https://`.
- The second prints `401`. If it prints `200`, stop your tunnel or proxy at once: anyone can read your logs.
- The third shows the header, if you turned HSTS on.
- The fourth must fail, with "refused" or a timeout.

Then open `https://logs.example.com` on your phone, log in, choose a container and press **Go live**. Make that container print something: the line must appear within about a second. If lines come late or the switch says "Reconnecting", something in front of the hub holds the answer back (point 3).

A login lasts 30 days, or until the hub restarts.

## Update

A script updates with one command. It is part of `v0.1.2` and later versions. In the folder of the install, download it and read it:

<!-- step: update-fetch -->
```bash
curl -fsSL -o update.sh https://raw.githubusercontent.com/samred-adebayo/logs-aggregator/v0.1.2/deploy/update.sh
```

<!-- not in CI: it waits for a person -->
```bash
less update.sh
```

Then give it the version you want:

<!-- step: update-command -->
```bash
sh update.sh v0.1.2
```

- **It puts the version in `.env`,** downloads the images and starts them. It succeeds only when both programs say that version, both keep running and the page asks for the password. The old `.env` is in `.env.old`. So don't edit the version in `.env` by hand before you use the script.
- **When the new version has a newer format of the store,** it stops the containers and copies the store to `store-copy` first, and replaces an older copy there. It checks before that whether there is room for it. The copy holds all your logs and the hub's key, so treat it as a secret, and delete it once you are sure: `sudo rm -r store-copy`.
- **It uses `sudo` only for a copy:** to measure, make and replace it, or to read one you give it and put it back. It says so first. `sudo` may ask for your own password. An update without a copy needs no `sudo`.
- **It never writes `compose.yaml`.** It says when the new version has a new one, when only you changed yours, or both.
- **When a check fails, it does not go back by itself.** It prints the command that does. You can run it again after it failed or was stopped, such as after a port that was taken.

The store, the password and the agent's key stay. Lines that your apps print meanwhile arrive afterwards. You have to log in again. Nothing updates by itself.

### Update by hand

Before you update by hand, check [the table of versions](#versions): it says when an update needs a [copy of the store](#copy-the-store-before-an-update-that-changes-its-format), or a new `compose.yaml`. Then put the new version in `.env`, download it and start it:

<!-- step: update -->
```bash
sed -i.old 's/^LOGS_AGGREGATOR_VERSION=.*/LOGS_AGGREGATOR_VERSION=v0.1.1/' .env
docker compose pull
docker compose up -d
```

If a start fails because port 7071 is taken, do what [step 6](#6-start-the-hub) says, then run `docker compose up -d`.

<!-- step: running-version -->
```bash
docker compose exec hub hub -version
docker compose exec agent agent -version
```

## Go back to the version before

With the update script, give it the old version:

<!-- step: back-command -->
```bash
sh update.sh v0.1.1
```

If the version you leave changed the store's format, the script refuses that, and you also give it the copy from before the update:

<!-- step: back-copy-command -->
```bash
sh update.sh v0.1.1 store-copy
```

With a copy it **deletes the hub's store and puts the copy in its place.** Lines from after the copy come back only as far as Docker still has them.

By hand:

<!-- step: rollback -->
```bash
sed -i.old 's/^LOGS_AGGREGATOR_VERSION=.*/LOGS_AGGREGATOR_VERSION=v0.1.0/' .env
docker compose pull
docker compose up -d
```

If the newer version changed the store's format, the older hub refuses to open it, and you need the copy from before the update.

### Versions

| Version | Format of the store | Before you update to it |
|---|---|---|
| `v0.1.0` | 2 | The first release |
| `v0.1.1` | 2 | Nothing to do. `compose.yaml` is the same as in `v0.1.0` |

The file `deploy/store-format` at a version's tag holds the same number. The update script reads it.

### Copy the store before an update that changes its format

<!-- step: copy -->
```bash
docker compose stop &&
sudo rm -rf store-copy.new &&
sudo docker compose cp -a hub:/data store-copy.new &&
sudo rm -rf store-copy &&
sudo mv store-copy.new store-copy
docker compose start
```

If the hub was killed, such as by a crash or a power cut, let it start and stop normally once before the copy (`docker compose up -d`, then the commands above). Otherwise a file `logs.db-wal` stays beside the store, and the update script will not take that copy.

`store-copy` then holds all your logs and the hub's key, so treat it as a secret. It needs as much free disk as the store. Running the commands again replaces the copy, once the new one is complete, and needs that much disk once more while they run. If one of them shows an error, look at it before you update: `store-copy` may still be an older copy. Delete it once you are sure: `sudo rm -r store-copy`.

To go back with it, first put the old version in `.env` (the `sed` line above). Then put the copy back. This deletes the hub's volume and fills a new one, because a leftover of the old store, such as `logs.db-wal`, can damage the restored one.

<!-- step: restore -->
```bash
sudo ls store-copy/logs.db &&
docker compose pull &&
docker compose stop &&
docker compose create &&
docker compose rm -f hub &&
docker volume rm logs-aggregator_hub-data &&
docker compose create &&
sudo docker compose cp -a store-copy/. hub:/data
```

The first command stops everything when there is no copy. The first `create` makes sure that there is a volume to delete, also after an earlier try that broke off.

Go on only if the block above ended without an error. Otherwise run that block again: the copy is still there.

<!-- step: restore-start -->
```bash
docker compose up -d
```

Lines from after the copy come back as far as Docker still has them.

## Change the password

<!-- step: new-password -->
```bash
docker compose run --rm --no-deps hub password -password-file /secrets/login
docker compose restart hub
```

The restart makes the new password count, and logs every browser out. This also helps if you forgot the old one. The agent writes one message about an `unknown stream byte`, because the command ran in a terminal. It is harmless.

## When something is wrong

Look at what both programs say about themselves:

<!-- step: logs -->
```bash
docker compose logs --tail 50
```

### The agent does not get in

The agent's log says why, and it tries again by itself.

- **`join token expired`, `already used` or `not recognised`:** make a new token (the command of step 7), then run the command below.
- **`this host already has an enrolled agent`:** the agent lost its key, such as when its volume was deleted. Shut the old one out with `docker compose exec hub hub revoke "NAME"`, where `NAME` is the host in the message `enrolled agent for host`, or in the page's list. Then do the same. The host keeps its history.

<!-- step: agent-again -->
```bash
docker compose restart agent
docker compose logs --tail 5 hub
```

### One of your containers is missing

The agent can't read a container that runs with a terminal (`tty: true` in its compose file, or `docker run -t`). It says so once in its own log: `unknown stream byte ... in frame header`. Take the terminal away, if the app doesn't need it. A container that never printed anything is not in the list either.

### The hub does not start

- **`password file: ... no such file or directory`:** set the password (step 5), then `docker compose up -d`.
- **`permission denied` for `/secrets/login`, or while setting the password:** the folder does not belong to the hub's user. Run `sudo chown -R 65532:65532 secrets/hub`.
- **`bind source path does not exist`:** a folder of step 3 is missing.
- **`port is already allocated` or `address already in use`:** see [step 6](#6-start-the-hub).

## Remove it

`docker compose down` stops and removes the two containers and keeps the store and the key, so `docker compose up -d` brings everything back. **`docker compose down -v` also deletes the store:** all collected logs are gone. Then delete the folder, with `sudo` because of `secrets/hub`.

## Where everything is

| What | Where | Who can read it |
|---|---|---|
| The password's hash | `secrets/hub/login` | The hub's user, root |
| The join token, for an hour | `secrets/agent/token`, until you delete it | You, root |
| The store: your logs, and hashes of keys | Volume `logs-aggregator_hub-data` | The hub's user, root |
| The hub's certificate and key | `hub.pem` in the same volume | The hub's user, root |
| The agent's key | Volume `logs-aggregator_agent-data` | Root |

"Root" includes every user of the server who may run `docker`. No secret is in an image, in `compose.yaml` or in `.env`.

**What can reach what:** from outside, nothing reaches the hub but your tunnel or proxy. On the server, every user can open `127.0.0.1:7071`, and gets the login. The port for agents (7070) is not published. The server itself can still reach it at the container's own address; it is encrypted and lets in only an agent with a key.

## For the owner of the repository: the first release

Pushing a tag such as `v0.1.0` makes GitHub build both images and publish them, if the CI run on `main` for exactly that commit has passed. Merging alone publishes nothing.

1. After the merge, wait until the CI run of that merge on `main` is green (under the repository's **Actions**). Then, on your own computer:

   <!-- not in CI: it publishes -->
   ```bash
   git switch main
   git pull
   git tag v0.1.0
   git push origin v0.1.0
   ```

2. Wait until the **Release** run under the repository's **Actions** is green. If you pushed the tag too early, that run fails and publishes nothing: once CI is green, open the failed **Release** run and re-run it.
3. GitHub makes new packages **private**, and then your server can't download them. Make both public, once: on your GitHub profile open **Packages**, choose `logs-aggregator-hub`, then **Package settings** > **Danger Zone** > **Change visibility** > **Public**. Do the same for `logs-aggregator-agent`. A public package [can't be made private again](https://docs.github.com/en/packages/learn-github-packages/configuring-a-packages-access-control-and-visibility); these hold only what is in the public repository.

For a later version, before its tag, change these in one pull request:

- the line `VERSION=` in `deploy/setup.sh`: the **Release** run refuses a tag that differs from it;
- the version in the link that downloads `setup.sh`, under [Install](#install), and in the text there;
- the version in the link that downloads `update.sh`, under [Update](#update), and in the command there: the **Release** run refuses a tag that differs from the link's;
- a row in [the table of versions](#versions).
