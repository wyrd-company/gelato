# Changelog

## 0.1.0

### Breaking

- The first release of Gelato provides a self-hosted Git server based on Charm Soft Serve. Pull `ghcr.io/wyrd-company/gelato:0.1.0` and follow [the OpenBao setup guide](https://wyrd.foo/docs/gelato/run-gelato-with-openbao/) to start a server. Building from source requires Go 1.27.4 or later.
  
  **Git access.** Serve repositories over SSH, HTTP or the Git daemon, and browse files and history in the terminal. OpenBao-signed SSH certificates identify users and grant read, write or admin access globally or by repository. Creating or importing a repository requires sign-in and write access to its path. Repository-specific read, write and admin grants match the stored path exactly, including letter case. A `repo:<path>:none` or `repo:<path>:no-access` principal matches regardless of letter case and sets aside global read and write grants for that repository. A server-administrator principal such as `access-level:admin` still grants admin access. When managing collaborators, you can grant up to your own access level on the repository. Server administrators can grant any level. Managing webhooks requires repository admin access. [Push your first repository](https://wyrd.foo/docs/gelato/push-your-first-repository/).
  
  **Repository paths.** Gelato stores each repository under one stable name and accepts the optional `.git` suffix in Git URLs. It refuses paths that would nest inside or alias another repository, including names that would share a directory on a case-insensitive file system. Creating, importing or renaming a repository requires a destination directory that does not already exist.
  
  **Data paths and recovery.** Run each Gelato server with its own data path and database. Gelato locks the data path at startup and refuses to start a second server on that path. On restart, Gelato finishes interrupted renames and deletions before serving when the recorded operation and the directories agree. If recovery needs an operator, Gelato keeps the record, reports what it found and stops startup. After an interrupted create or import, Gelato keeps and logs any leftover directory. That directory keeps its name taken. A server administrator can free it over SSH with `repo delete <name>`, including for a name with no repository. [Read the deployment and recovery guide](https://wyrd.foo/docs/gelato/run-gelato-with-openbao/#keep-one-server-on-each-data-volume).
  
  **Git LFS.** Store and fetch large files over HTTP or SSH. Uploads require write access and Gelato verifies the contents before making a new object available. The upload limit is 1 GiB by default. Enable LFS over SSH to transfer objects with a certificate. File locks require a server user account. [Store large files with Git LFS](https://wyrd.foo/docs/gelato/store-large-files-with-git-lfs/).
  
  **NATS.** Send signed commands to create or rename a repository, or create branches and tags. Use a certificate with a server-administrator principal and send each signed action to its own subject. Subscribe to repository events by repository path or event type. Push events name the authenticated pusher when available. Go and TypeScript packages provide the message types. [Send an admin command](https://wyrd.foo/docs/gelato/send-admin-commands/) and [subscribe to repository events](https://wyrd.foo/docs/gelato/subscribe-to-repository-events/).
  
  **Imports and mirrors.** Import a repository, schedule mirror pulls, and optionally push changed refs back to the remote. Remote push force-pushes changed refs for mirrors. Remote operations require Git 2.37 or later. HTTP, HTTPS and Git remotes must resolve to public addresses. Use SSH for an internal remote. When `ssh.client_allowed_hosts` is set, every SSH remote must match it. With an empty list, only server administrators may import from SSH remotes. Imports and mirror pulls have a configurable ten-minute limit by default. Remote pushes have a separate five-minute limit by default. Request LFS objects explicitly when importing. [Mirror a repository](https://wyrd.foo/docs/gelato/mirror-a-repository/) and [configure remote push](https://wyrd.foo/docs/gelato/push-changes-back-to-a-remote/).
  
  **Receive hooks.** Install custom hooks to enforce push policy. A failing pre-receive hook rejects the push, and a failing update hook rejects its ref. Post-receive and post-update hooks report failures after acceptance. [Run your own hooks](https://wyrd.foo/docs/gelato/run-your-own-hooks/).

### Fixes

- Git LFS uploads on SQLite queue object records so concurrent uploads can complete. If the server cannot look up credentials during an upload, it returns a server error.
  
  Git HTTP treats expired access tokens in the `token` authorization scheme as invalid credentials, including on servers that allow anonymous access.
- Repository settings and other SQLite writes can complete alongside concurrent Git LFS uploads.
