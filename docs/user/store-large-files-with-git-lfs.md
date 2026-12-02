---
title: Store large files with Git LFS
product: gelato
order: 4
---

Gelato stores Git LFS objects for its repositories. People signed in with an OpenBao-signed SSH certificate push and fetch them over SSH, and anonymous readers fetch them over HTTP with a clone. You need [Git LFS](https://git-lfs.com) installed, a repository cloned over SSH, and a certificate that may write to it.

## Have LFS over SSH turned on

A certificate works only over SSH, so Gelato must serve Git LFS over SSH too. A server administrator turns it on with [`lfs.ssh_enabled`](reference/configuration-reference.md#lfsssh_enabled), for example by adding this to the container's settings and restarting it:

```bash
  --env GELATO_LFS_SSH_ENABLED=true \
```

[`lfs.enabled`](reference/configuration-reference.md#lfsenabled) must stay `true`, its default. Without LFS over SSH, a push of LFS objects with a certificate fails.

## Track and push large files

In your clone, set Git LFS up once, and tell it which files to store:

```bash
git lfs install
git lfs track "*.bin"
git add .gitattributes
```

`git lfs track` writes the pattern into `.gitattributes`, which the repository keeps. Add, commit and push the large files as usual:

```bash
git add big.bin
git commit -m "Add a large file"
git push
```

The push uploads the objects before the commit:

```text
Uploading LFS objects: 100% (1/1), 200 KB | 0 B/s, done.
```

Gelato refuses to store an object larger than [`lfs.max_object_bytes`](reference/configuration-reference.md#lfsmax_object_bytes), 1 GiB unless the server sets another limit. Git LFS then reports the refusal, and the push fails without changing the repository:

```text
LFS: batch response: status 403 from server (error: forbidden: object is larger than this server accepts)
error: failed to push some refs to 'gelato:assets'
```

Git LFS may also suggest turning on `locksverify` for the remote. Leave it off: file locks belong to user accounts, which a certificate identity does not have, so `git lfs lock` answers `locks need a user account on this server`.

## Fetch large files

A clone or pull over SSH fetches the objects of the files it checks out. Check which files Git LFS manages:

```bash
git lfs ls-files
```

```text
2db7399605 * big.bin
```

Anonymous readers who [clone a public repository over HTTP](clone-over-http-or-git-daemon.md) get the LFS objects with it, while the server allows anonymous reads.
