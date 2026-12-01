# Demo recording

`task demo` records [`docs/user/assets/demo.gif`](../user/assets/demo.gif),
the recording for the README. Commit the new GIF with the change that made it
stale.

The recording shows Gelato refusing a plain SSH key, OpenBao signing the key
with read access, and the certificate opening Gelato's terminal UI. The user
then browses a repository's README, a file and its commit history.

## What it runs

[`record.sh`](record.sh) does the whole run, from a clean checkout, in Docker:

1. It builds and starts the demo stack in [`docker-compose.yml`](../../docker-compose.yml)
   as its own Compose project, `gelato-demo`. [`compose.yml`](compose.yml)
   publishes none of the stack's ports, so the run never clashes with a stack
   you started yourself.
2. It builds the recorder from [`Dockerfile`](Dockerfile) and runs
   [`run.sh`](run.sh) in it. The recorder shares Gelato's network namespace,
   so `localhost:23231` is Gelato, as in the README.
3. `run.sh` makes a throwaway admin key and has OpenBao sign it for
   `role:admin`. [`seed.sh`](seed.sh) creates three synthetic repositories
   with it and pushes their history.
4. VHS plays [`demo.tape`](demo.tape) and writes the GIF, owned by you.
5. It removes the stack and its volumes, on success or failure. The keys only
   ever exist inside the recorder, which is removed too. The images it built,
   `gelato-demo-gelato` and `gelato-demo-recorder`, stay as build cache.

Everything in the recording is synthetic: the people, the shop and its code,
the keys, and OpenBao's dev-mode root token from `docker-compose.yml`. Every
SSH connection reads only a throwaway `ssh_config`, never another SSH
configuration, key or agent.

## Pinned tools

The recorder is built from the VHS image, pinned by digest, which brings VHS,
ttyd, ffmpeg, Chromium and the DejaVu Sans Mono font. The Dockerfile adds
exact Debian versions of OpenSSH and Git, and the OpenBao CLI from the same
pinned image as the demo stack.

APT reads only the Debian trixie archives as they were at `DEBIAN_SNAPSHOT`
on [snapshot.debian.org](https://snapshot.debian.org), never the live
archive. The two packages and every package they pull in are therefore the
same on every build.

Renovate updates the images through its Dockerfile manager, and proposes new
OpenSSH and Git versions through a custom manager in
[`renovate.json`](../../renovate.json). No datasource lists Debian snapshots,
so the snapshot moves by hand, in the same change as the package versions:
set `DEBIAN_SNAPSHOT` to a timestamp that has them. Renovate's pull request
says so, and the recorder build fails with "Version ... was not found" until
the snapshot has them.

## What it needs

- Docker with Compose 2.24 or later, and network access to pull the images.
  The VHS image is about 3 GB.
- Bash and Task

## Changing it

Change what the user does in `demo.tape`, and the repositories they see in
`seed.sh`. Run `task demo`, then watch the whole GIF before committing it.
