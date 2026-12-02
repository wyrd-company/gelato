---
title: Run your own hooks on every push
product: gelato
order: 13
---

Gelato runs Git server hooks that you put in the `hooks` folder of its data path, for every repository on the server. A `pre-receive` or `update` hook can refuse a push, and its output reaches the person who pushed. This guide adds an `update` hook that keeps published tags from changing. You need a shell on the machine or container that runs Gelato.

## Write the hook

Gelato runs four hooks, each when Git does, with Git's arguments and input:

| Hook | Runs | Refuses |
| --- | --- | --- |
| `pre-receive` | Once per push, before any ref changes. Reads one line per ref on standard input: `<old> <new> <ref>`. | The whole push, when it exits with a status other than 0. |
| `update` | Once per ref, before the ref changes, with the arguments `<ref> <old> <new>`. | That ref only. |
| `post-receive` | Once per push, after the refs changed, with the same input as `pre-receive`. | Nothing: the push stays accepted, and Git reports the failure. |
| `post-update` | Once per push, after the refs changed, with the changed refs as arguments. | Nothing. |

A hook also finds the repository path in `SOFT_SERVE_REPO_NAME`, the repository's folder in `SOFT_SERVE_REPO_PATH`, and the name of the person who pushed in `SOFT_SERVE_USERNAME`. An object ID of forty zeros stands for a ref that does not exist: `<old>` for a new ref, `<new>` for a deleted one.

Save this script as `update`:

```sh
#!/bin/sh
# Refuse to move or delete a tag once it has been pushed.
ref=$1 old=$2
case $ref in
refs/tags/*)
  if [ "$old" != 0000000000000000000000000000000000000000 ]; then
    echo "$SOFT_SERVE_REPO_NAME: tag ${ref#refs/tags/} is published and cannot change" >&2
    exit 1
  fi
  ;;
esac
```

## Install it

Copy the hook into the `hooks` folder of Gelato's data path, `/gelato/hooks` in the container image, and make it executable. For a container named `gelato`:

```bash
docker cp update gelato:/gelato/hooks/update
docker exec gelato chmod 755 /gelato/hooks/update
```

Gelato runs the hook from the next push on; it needs no restart. It runs only executable files with the four hook names, so the `update.sample` it writes on first start is an example and never runs.

## Check it

In a clone of a repository, here `platform/api` on the server `git.example`, push a tag, then try to move it:

```bash
git tag v1
git push origin v1
git tag -f v1 HEAD~1
git push -f origin v1
```

The second push is refused with the hook's message:

```text
remote: platform/api: tag v1 is published and cannot change
remote: Error: custom hook failed
remote: error: hook declined to update refs/tags/v1
To ssh://git.example:23231/platform/api
 ! [remote rejected] v1 -> v1 (hook declined)
```

Gelato sends [webhooks](reference/ssh-command-reference.md#repo-webhook), publishes [repository events](reference/nats-message-reference.md#repository-events) and starts a [remote push](push-changes-back-to-a-remote.md) for a ref only after the `pre-receive` and `update` hooks allow it.
