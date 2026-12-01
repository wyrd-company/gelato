---
gelato: major
---

Imports, mirror syncs and remote pushes reach only public addresses or ssh hosts the operator allows. `http`, `https` and `git` remotes, and LFS endpoints given at import, must resolve to public addresses for every user, server admins included, and git no longer follows HTTP redirects for them. `ssh` remotes need a server admin, or a host listed in the new `ssh.client_allowed_hosts` setting. Mirror syncs and remote pushes check stored remotes again with the repository owner's access; a repository with no owning user counts as a server admin's. The new `ssh.client_strict_host_key_checking` setting is `accept-new` (the default) or `yes`, and the server's ssh client never prompts. These operations need git 2.33 or newer and are turned off with an older git.

A failed import now returns `import failed` to the caller over SSH and NATS, and leaves nothing behind. Git LFS objects are fetched only when an import asks for them with `--lfs` or `--lfs-endpoint` and LFS is enabled, and a fetched object is stored only if it was asked for and its content matches its ID. Imports and mirror syncs now fetch every missing LFS object, where before a repository with fewer than 20 objects got none, and a mirror sync no longer fails on objects it already has.

Webhook and LFS requests also refuse IPv6 addresses that carry an IPv4 address (6to4, NAT64, Teredo, IPv4-compatible), and address errors no longer include resolver details. A data path containing a double quote or a line break is refused.
