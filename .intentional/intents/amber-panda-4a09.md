---
gelato: major
---

The first release of Gelato provides a self-hosted Git server based on Charm Soft Serve. Pull `ghcr.io/wyrd-company/gelato:0.1.0` and follow [the OpenBao setup guide](https://wyrd.foo/docs/gelato/run-gelato-with-openbao/) to start a server. Building from source requires Go 1.27.4 or later.

**Git access.** Serve repositories over SSH, HTTP or the Git daemon, and browse files and history in the terminal. OpenBao-signed SSH certificates identify users and grant read, write or admin access globally or by repository. Sign in to create, import or administer repositories. A repository-specific denial takes precedence over a global grant. Collaborators can delegate up to their own level, and webhook administration requires repository admin access. [Push your first repository](https://wyrd.foo/docs/gelato/push-your-first-repository/).

**Git LFS.** Store and fetch large files over HTTP or SSH. Uploads require write access and Gelato verifies the contents before making a new object available. The upload limit is 1 GiB by default. Enable LFS over SSH to transfer objects with a certificate. File locks require a server user account. [Store large files with Git LFS](https://wyrd.foo/docs/gelato/store-large-files-with-git-lfs/).

**NATS.** Send signed commands to create or rename a repository, or create branches and tags. Each signed action goes to its own subject. Subscribe to repository events by repository path or event type. Push events name the authenticated pusher when available. Go and TypeScript packages provide the message types. [Send an admin command](https://wyrd.foo/docs/gelato/send-admin-commands/) and [subscribe to repository events](https://wyrd.foo/docs/gelato/subscribe-to-repository-events/).

**Imports and mirrors.** Import a repository, schedule mirror pulls, and optionally push changed refs back to the remote. Remote push force-pushes changed refs for mirrors. Use Git 2.37 or later for remote operations, public addresses for HTTP, HTTPS and Git remotes, and an allowed SSH host for an internal remote. Imports and mirror pulls have a configurable ten-minute limit by default. Remote pushes have a separate five-minute limit by default. Request LFS objects explicitly when importing. [Mirror a repository](https://wyrd.foo/docs/gelato/mirror-a-repository/) and [configure remote push](https://wyrd.foo/docs/gelato/push-changes-back-to-a-remote/).

**Receive hooks.** Install custom hooks to enforce push policy. A failing pre-receive hook rejects the push, and a failing update hook rejects its ref. Post-receive and post-update hooks report failures after acceptance. [Run your own hooks](https://wyrd.foo/docs/gelato/run-your-own-hooks/).
