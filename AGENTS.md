# Gelato

Gelato is a self-hosted Git server forked from Charm Soft Serve. It adds OpenBao SSH certificate authentication, NATS administration and repository events, and optional pushes back to imported repositories' remotes.

## Why this exists

- Host Git repositories on infrastructure you control and let other services administer them and react to repository changes.

## Outcomes

- Clone, fetch, and push over SSH. With OpenBao authentication enabled, use an OpenBao-signed SSH certificate whose principals determine repository access.
- Send signed repository administration requests over NATS and subscribe to repository events by repository path or event type.
- Refresh mirrors from their source remotes on a schedule and optionally push local ref changes back to a configured remote.

## Glossary

- [Access level](docs/terms/access-level.yml): The permission a user has for all repositories or for a specific repository, expressed as no access, read-only, read-write, or admin.
- [Admin command](docs/terms/admin-command.yml): A request to Gelato over NATS to manage a repository, branch, or tag.
- [Admin envelope](docs/terms/admin-envelope.yml): The NATS message body carrying an admin command's signed payload, signature, and OpenBao-signed SSH certificate.
- [Admin response](docs/terms/admin-response.yml): Gelato's reply to an admin command, reporting success or failure and any result.
- [Certificate principal](docs/terms/certificate-principal.yml): A named value in an SSH certificate that Gelato interprets as an identity or an access grant.
- [Mirror](docs/terms/mirror.yml): A Gelato repository imported with the intent to keep its refs in sync with the source remote.
- [Mirror pull](docs/terms/mirror-pull.yml): A scheduled refresh that brings a mirror's refs up to date with its remote.
- [NATS subject](docs/terms/nats-subject.yml): A message address that routes an admin command or lets consumers subscribe to repository events.
- [OpenBao-signed SSH certificate](docs/terms/openbao-signed-ssh-certificate.yml): An SSH user credential that binds a public key to principals under the OpenBao signing authority Gelato trusts.
- [Remote](docs/terms/remote.yml): An external Git repository configured as a source or destination for Git refs.
- [Remote push](docs/terms/remote-push.yml): Gelato's optional push of a local ref update or deletion back to a repository's remote.
- [Repository event](docs/terms/repository-event.yml): A notification Gelato publishes over NATS to report a completed repository operation.
- [Repository import](docs/terms/repository-import.yml): The creation of a Gelato repository from an existing Git repository that becomes its remote.
- [Repository path](docs/terms/repository-path.yml): The server-relative name that identifies a Gelato repository, optionally containing slash-separated namespace segments.

## Orient

```tree
.
├── cmd/soft/                   # Builds the gelato binary, including the serve, browse, and hook commands
├── docs/decisions/             # Decision records
├── docs/specifications/        # Specifications and their definitions; the server embeds the configuration schema
├── docs/user/reference/        # Generated reference pages and message definition copies; never edit by hand
├── git/                        # Repository and Git object helpers shared across the server
├── internal/docgen/            # Generates docs/user/reference/ from the commands, configuration schema and messages
├── pkg/
│   ├── backend/hooks.go        # Receive hooks and remote pushes
│   ├── certauth/               # OpenBao trust and certificate principal interpretation
│   ├── events/                 # Repository event publication
│   ├── git/                    # Git protocol service handlers and LFS transfers
│   ├── jobs/mirror.go          # Scheduled mirror pulls
│   ├── messages/               # Go definitions for the NATS message contracts
│   └── natsadmin/              # Signed admin command verification and dispatch
├── packages/gelato-messages/   # TypeScript message definitions, kept in sync with Go by hand
└── testscript/                 # End-to-end scripts exercising the gelato binary
```

- Check Go and TypeScript message definitions against each other when either changes. The tests compare them only for repository events, through `packages/gelato-messages/testdata/repository-events.json`: the Go test checks the file against Gelato's encoder, and the TypeScript test decodes it.
- Add or change a setting in both `docs/specifications/configuration.schema.v1.json` and `pkg/config/config.go`. The template in `pkg/config/file.go` writes the first `config.yml`; update it when it holds the setting.
- Run `task docs:generate` after changing a command, a flag, a setting, a message definition or their doc comments, and commit the result. `task check` fails until the reference matches the source.
- Start the server locally with `task dev`.
- Never edit the release chain files listed in `.toha.json` by hand. Apply the template again, as [Change the release workflows](CONTRIBUTING.md#change-the-release-workflows) describes. `.github/actions/intentional/action.yml` holds the Intentional CLI pin, which Renovate moves.
- Never run `go test` on a shared workspace host. `task test` and `task check` run the SQLite and PostgreSQL 17 suites in containers on a private network and clean up after themselves. Hosted CI sets `GELATO_TEST_HOST=1` to run the SQLite suite directly and runs the PostgreSQL 17 suite in a separate job. For a package, `-run` or `-count`, run `task test:container -- ./pkg/git -run X -count=5`. See [Run the Go tests in a container](CONTRIBUTING.md#run-the-go-tests-in-a-container).
- Run the `ci` workflow checks locally with `task check`. Use `task --list` to see the available tasks.
- When updating `golang.org/x/vuln` (govulncheck), assess the upstream tag history and changes when release notes are unavailable; the project has not consistently published release notes. Make the update decision from that evidence without requiring release notes for this dependency.
- `github.com/charmbracelet/x/ansi` does not publish release notes. Review the changes between the upstream version tags and use that comparison to decide whether to accept the update.
