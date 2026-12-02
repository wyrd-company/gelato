---
title: Push your first repository with a certificate
product: gelato
order: 1
---

In this tutorial we run Gelato on our own machine, have OpenBao sign an SSH certificate for us, and use it to create a repository, clone it and push a commit. Then we see how the certificate's principals decide what we may do. It takes about fifteen minutes, most of it while Docker builds Gelato.

We need Docker with Compose, Git, and the OpenSSH client (`ssh` and `ssh-keygen`). Everything we make lives in `~/gelato-tutorial`, and the last step removes it.

![A terminal session that follows this tutorial: Gelato refuses Ada's plain key, OpenBao signs it with write access, and Ada creates the repository hello, clones it, pushes a commit and reads the file back; signed again with read access only, the next push is refused.](assets/tutorial.gif)

## Start the demo stack

The demo stack runs Gelato together with OpenBao, which signs certificates, and NATS. It is made for trying Gelato locally: its OpenBao runs in development mode with a fixed root token.

Make a folder for the tutorial, clone Gelato into it and start the stack:

```bash
mkdir ~/gelato-tutorial
cd ~/gelato-tutorial
git clone https://github.com/wyrd-company/gelato.git
cd gelato
docker compose up --build --detach --wait
```

The first run builds Gelato, which takes a few minutes. When Compose returns, check that the three services are running:

```bash
docker compose ps --services --status running
```

```text
gelato
nats
openbao
```

Stay in this `gelato` folder: the `docker compose` commands below run from it.

## Make a key

Make an SSH key for a user called Ada:

```bash
ssh-keygen -t ed25519 -N '' -C ada -f ~/gelato-tutorial/ada
```

`ssh-keygen` writes the private key `ada` and the public key `ada.pub` into `~/gelato-tutorial`.

Now write an SSH configuration that signs in to the demo server, under the name `gelato`, with this key and nothing else:

```bash
cat > ~/gelato-tutorial/ssh_config <<'EOF'
Host gelato
  HostName localhost
  Port 23231
  User ada
  IdentityFile ~/gelato-tutorial/ada
  IdentitiesOnly yes
  StrictHostKeyChecking accept-new
  UserKnownHostsFile ~/gelato-tutorial/known_hosts
EOF
```

## Try to sign in

Ask Gelato for its list of repositories:

```bash
ssh -F ~/gelato-tutorial/ssh_config gelato repo list
```

```text
Warning: Permanently added '[localhost]:23231' (ED25519) to the list of known hosts.
ada@localhost: Permission denied (publickey,keyboard-interactive).
```

`ssh` recorded the server's host key, and Gelato turned the key away. Gelato lets in only keys with an OpenBao-signed SSH certificate, so a plain key is not enough.

## Have OpenBao sign the key

Ask the demo stack's OpenBao to sign Ada's public key, and save the certificate next to the key:

```bash
docker compose exec -T openbao bao write -field=signed_key ssh/sign/gelato \
  public_key=- valid_principals=user:ada,access-level:write \
  < ~/gelato-tutorial/ada.pub > ~/gelato-tutorial/ada-cert.pub
```

The certificate's principals say who we are and what we may do. `user:ada` names us, and `access-level:write` lets us read and write every repository. Look at them:

```bash
ssh-keygen -L -f ~/gelato-tutorial/ada-cert.pub
```

Among other lines, it shows the principals and the hour the certificate is valid for:

```text
        Valid: from 2026-12-01T13:17:31 to 2026-12-01T14:18:01
        Principals:
                access-level:write
                user:ada
```

`ssh` finds `ada-cert.pub` beside the key `ada` and presents it when it signs in.

## Create a repository

Now ask Gelato to create a repository called `hello`:

```bash
ssh -F ~/gelato-tutorial/ssh_config gelato repo create hello
```

```text
ssh://localhost:23231/hello.git
Created repository hello
```

This time Gelato let us in: it checked that OpenBao signed the certificate, and `access-level:write` allows creating a repository.

The name we gave, `hello`, is the repository's path. A path can have segments, such as `team/hello`, made of letters, digits, `-`, `_` and `.`. Git URLs add `.git` to it, as in the address Gelato printed, and Gelato takes `hello.git` to mean `hello`. It refuses a path whose segments before the last end in `.git`, in any letter case, such as `team.git/hello`, which would put the repository inside another one, and a path that still ends in `.git` once that `.git` is taken off, such as `hello.git.git`. A last segment that ends in `.git` spelled otherwise, such as `notes.GIT`, is a path of its own. Paths that differ only in letter case are different repositories, but on a server whose data directory ignores letter case only one of them can exist.

## Clone it and push a commit

Tell Git to use the same SSH configuration, and clone the repository:

```bash
export GIT_SSH_COMMAND="ssh -F $HOME/gelato-tutorial/ssh_config"
cd ~/gelato-tutorial
git clone gelato:hello
```

```text
Cloning into 'hello'...
warning: You appear to have cloned an empty repository.
```

The repository is empty. Add a README, commit it as Ada, and push it to a `main` branch:

```bash
cd hello
git config user.name "Ada Example"
git config user.email ada@example.com
printf '# Hello\n\nMy first repository on Gelato.\n' > README.md
git add README.md
git commit -m "Say hello"
git branch -M main
git push -u origin main
```

The push ends with:

```text
To gelato:hello
 * [new branch]      main -> main
branch 'main' set up to track 'origin/main'.
```

Ask Gelato for the file we pushed:

```bash
ssh -F ~/gelato-tutorial/ssh_config gelato repo blob hello main README.md
```

```text
# Hello

My first repository on Gelato.
```

## See what the principals allow

Go back to the `gelato` folder and have OpenBao sign the same key again, this time with `access-level:read` instead of `access-level:write`. The new certificate replaces the old one:

```bash
cd ~/gelato-tutorial/gelato
docker compose exec -T openbao bao write -field=signed_key ssh/sign/gelato \
  public_key=- valid_principals=user:ada,access-level:read \
  < ~/gelato-tutorial/ada.pub > ~/gelato-tutorial/ada-cert.pub
```

Make another commit and try to push it:

```bash
cd ~/gelato-tutorial/hello
printf 'Read-only now.\n' >> README.md
git commit -am "Try to change it"
git push
```

```text
Error: you are not authorized to do this
fatal: Could not read from remote repository.

Please make sure you have the correct access rights
and the repository exists.
```

The key is the same, but the certificate now grants only reading, so Gelato refuses the push. Reading still works:

```bash
git pull
```

```text
Already up to date.
```

## Clean up

Stop the demo stack, removing its data, and delete the tutorial folder:

```bash
cd ~/gelato-tutorial/gelato
docker compose down --volumes
cd ~
rm -rf ~/gelato-tutorial
unset GIT_SSH_COMMAND
```

## What we did

We started Gelato with OpenBao, saw Gelato refuse a plain SSH key, and had OpenBao sign a certificate whose principals gave us write access. With it we created a repository, cloned it and pushed a commit. Signing the key again with read access only took away the right to push, with no change on the server.

Next:

- [How certificate principals grant access](certificate-principals.md) explains every principal Gelato reads.
- [Browse repositories in the terminal](browse-repositories.md) shows the interface `ssh` opens without a command.
- [Run Gelato with OpenBao certificates](run-gelato-with-openbao.md) sets Gelato up for real use.
