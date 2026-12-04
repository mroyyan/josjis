# Deploying on push (GitHub and GitLab)

An administrator can let a site redeploy itself when its branch is pushed.

1. Open the site's Deployments page, fill in the Deploy form (repository, branch, folder) and press **Auto-deploy**. Choose `github` or `gitlab` and confirm with a code.
2. The panel shows a **secret** once. Put it in the repository's webhook settings:
   * GitHub: payload URL `https://your-address/hooks/<site>`, content type `application/json`, the secret, the **push** event only.
   * GitLab: URL the same, **Secret token** = the secret, trigger **Push events**.
3. Pushes to exactly that branch (or tag) redeploy the site. Other branches and other events are ignored, and a deleted branch never deploys. A deleted branch does remove the per-branch previews that were made for it (see [deploy-git.md](deploy-git.md#per-branch-previews)), and only those, because the signed request is the proof that the branch is gone.

## What a webhook can and cannot do

* It can only redeploy the repository, branch and folder the administrator fixed. There is no parameter to choose another, and the agent refuses anything that was not set up.
* It never runs anything from the repository, same as a manual deploy.
* GitHub requests are checked with HMAC-SHA256; GitLab requests with the secret token, in constant time. A wrong signature, an unknown site and a site without auto-deploy all answer `404`.
* A delivery id and a hash of the signed body are remembered for an hour (at most about 500 of each), so a replayed request does nothing, even with a changed `X-GitHub-Delivery` header (which the signature does not cover). Two pushes with exactly the same body within the hour count as one. The sender's address follows the rule in [security.md](security.md#behind-a-reverse-proxy-review-of-0350). Requests are rate limited per address and bodies over 10 MB are refused.
* Deployments run one at a time. A push that arrives while another task runs waits up to 10 minutes; a failure raises the usual alert.
* Everything is written to the audit log under the actor `webhook`.

## Making the panel reachable

The panel is private by default, so GitHub cannot reach it. (In [public mode](public-mode.md) it can, but then the whole sign-in page is exposed too; a proxy that exposes only `/hooks/` is the narrower choice.) Put a reverse proxy in front that exposes **only** `/hooks/`, and tell the panel which host name to accept. In the examples `PORT` is the panel's port from `/etc/josjis/panel.env` (a random one on a new install, 8888 on an older one):

```
# Caddy, on the same server
deploy.example.com {
	handle /hooks/* {
		reverse_proxy 127.0.0.1:PORT
	}
	respond 404
}
```

Add the host name to the panel with a drop-in (`sudo systemctl edit josjis-panel`), not by editing the unit file, which `josjis setup` and updates rewrite:

```
[Service]
ExecStart=
ExecStart=/usr/local/bin/josjis panel --listen ${JOSJIS_LISTEN} --data /var/lib/josjis --agent-socket /run/josjis/agent.sock $JOSJIS_EXTRA --allow-host deploy.example.com
```

The proxy must pass the sender's address in `X-Forwarded-For` (Caddy does); the panel uses the last entry of that header, and only for requests that arrive from this machine, to rate limit each sender separately. With a CDN or a second proxy in front of the local one, start the panel with `--trusted-proxy-hops N` (N proxies between the sender and the panel, default 1, from 1 to 10): the sender is then the N-th entry from the right. The same setting is used for the public status page ([uptime.md](uptime.md)).

Nothing but the webhook path is reachable that way: sign-in, the API and the pages stay private.
