# Gelato

Gelato is a self-hosted Git server forked from Charm Soft Serve. It adds OpenBao SSH certificate authentication, NATS administration and repository events, and optional pushes back to imported repositories' remotes.

## Why this exists

- Give Refinery a self-hosted Git service its workers can push to and its dispatcher can provision repositories and branches on.

## Outcomes

- Refinery workers clone, fetch, and push with Git over SSH using the OpenBao identity Refinery already issues.
- Refinery can manage repository structure over NATS using typed admin commands authenticated with an OpenBao SSH certificate and a request signature.
- Integrations can subscribe to repository operations by repository path or by event type.

## Glossary

- [Admin command](docs/terms/admin-command.yml) — A request to manage a repository, branch, or tag over NATS.
- [Admin envelope](docs/terms/admin-envelope.yml) — The message that carries an admin command's payload, signature, and SSH certificate.
- [Admin response](docs/terms/admin-response.yml) — Gelato's reply reporting the outcome of an admin command.
- [Certificate principal](docs/terms/certificate-principal.yml) — A value in an SSH certificate that can identify its holder or grant access in Gelato.
- [Mirror](docs/terms/mirror.yml) — An imported repository designated to track the refs of its source remote.
- [Mirror pull](docs/terms/mirror-pull.yml) — A scheduled refresh of a mirror from its remote.
- [NATS subject](docs/terms/nats-subject.yml) — The address that routes an admin command or repository event in NATS.
- [OpenBao-signed SSH certificate](docs/terms/openbao-signed-ssh-certificate.yml) — A credential that binds an SSH public key to principals trusted by Gelato.
- [Remote](docs/terms/remote.yml) — An external Git repository configured as a source or destination for Git refs.
- [Remote push](docs/terms/remote-push.yml) — Gelato's optional propagation of a ref update or deletion back to a remote.
- [Repository event](docs/terms/repository-event.yml) — A NATS notification that a repository operation occurred.
- [Repository import](docs/terms/repository-import.yml) — Creating a Gelato repository from an existing Git repository.
- [Repository path](docs/terms/repository-path.yml) — The server-relative name of a repository, such as `platform/api`.

## Orient

```tree
.
├── cmd/soft/                   # Builds the gelato binary, including the serve, browse, and hook commands
├── git/                        # Repository and Git object helpers shared across the server
├── pkg/
│   ├── backend/hooks.go        # Receive hooks and remote pushes
│   ├── certauth/               # OpenBao trust and certificate principal interpretation
│   ├── events/                 # Repository event publication
│   ├── git/                    # Git protocol service handlers and LFS transfers
│   ├── jobs/mirror.go          # Scheduled mirror pulls
│   ├── messages/              # Go definitions for the NATS message contracts
│   └── natsadmin/             # Signed admin command verification and dispatch
├── packages/gelato-messages/   # TypeScript definitions for the same NATS message contracts
└── testscript/                 # End-to-end scripts exercising the gelato binary
```

- Start the server locally with `task dev`.
- Run the same checks as CI with `task check`. Use `task --list` to see the available tasks.
