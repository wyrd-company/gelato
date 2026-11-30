# Demo recording

`task demo` records [`docs/user/assets/demo.gif`](../user/assets/demo.gif),
the animated recording at the top of the README. Commit the new GIF with the
change that made it stale.

The recording shows Gelato refusing a plain SSH key, OpenBao signing the key
with read access, and the certificate opening Gelato's terminal UI. The user
then browses a repository's README, a file and its commit history.

## What it runs

[`record.sh`](record.sh) does the whole run, from a clean checkout:

1. It builds and starts the demo stack in [`docker-compose.yml`](../../docker-compose.yml)
   as its own Compose project, `gelato-demo`, so it never touches a stack you
   started yourself.
2. It makes a throwaway admin key and has OpenBao sign it for `role:admin`.
3. [`seed.sh`](seed.sh) runs in a container on the stack's network, added by
   [`compose.yml`](compose.yml). It creates three synthetic repositories and
   pushes their history with the admin certificate.
4. VHS plays [`demo.tape`](demo.tape) in a shell that only sees a throwaway
   user key, its SSH configuration and the server's host key.
5. It removes the stack, its volumes and every key, on success or failure. The
   image it built, `gelato-demo-gelato`, stays as build cache.

Everything in the recording is synthetic: the people, the shop and its code,
the keys, and OpenBao's dev-mode root token from `docker-compose.yml`. The
shell does not read your SSH configuration, keys or agent.

## What it needs

- Docker with Compose, and network access to pull the images
- The OpenBao CLI, `bao`
- The OpenSSH client: `ssh`, `ssh-keygen` and `ssh-keyscan`
- [VHS](https://github.com/charmbracelet/vhs), with `ttyd` and `ffmpeg`
- The DejaVu Sans Mono font, so the GIF matches the committed one

The stack publishes ports 4222, 8222, 8200, 9418 and 23231 to 23233 on this
host. `record.sh` stops when one is taken, for example by a demo stack you
started with `docker compose up`.

Where Chromium's sandbox cannot start, such as in a container, VHS fails with
`could not start browser`. Run `VHS_NO_SANDBOX=true task demo` there.

## Changing it

Change what the user does in `demo.tape`, and the repositories they see in
`seed.sh`. Run `task demo`, then watch the whole GIF before committing it.
