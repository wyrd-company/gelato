# Contributing to Gelato

## Report an issue

Open a [bug report or feature request](https://github.com/wyrd-company/gelato/issues/new/choose). For a bug, include the Gelato version, how you run it, what you expected, and the steps and relevant logs that show what happened. Remove credentials from configuration and logs before posting. For a feature, describe what you want to accomplish and where the current behavior gets in the way.

## Set up

Open your Gelato checkout in a tool that supports [Dev Containers](https://containers.dev/) and let it build the repository's [devcontainer](.devcontainer/devcontainer.json). The container provides Go, Node.js, Docker, Task, and Python. Its setup script also installs Git LFS, golangci-lint, Intentional, and the Git hooks. The TypeScript tasks install their own dependencies.

If you build from source outside the devcontainer, use the Go version in [go.mod](go.mod) or later.

List the available tasks and start the server locally:

```sh
task --list
task dev
```

## Propose a change

Create a branch from `main` and use [Conventional Commits](https://www.conventionalcommits.org/), for example `fix(server): handle shutdown`. Update the relevant pages in [the user documentation](docs/user/) when behavior changes. If you change commands, flags, settings, or NATS message definitions, regenerate the reference and commit the result.

```sh
task docs:generate
```

Open a pull request against `main` or the active epic branch for work in an epic. Link the issue, describe the change from the user's perspective, and say how you verified it. Review feedback and CI results belong on the pull request.

## Check a change

Run the `ci` workflow checks locally before opening a pull request:

```sh
task check
```

`task check` includes the Go suite on SQLite and PostgreSQL 17. The [`ci` workflow](.github/workflows/ci.yml) runs the SQLite suite on the hosted runner and the PostgreSQL suite in a separate job backed by a PostgreSQL 17 service container. A failure in either job fails CI. The dependency audit, Release, and Publish to wyrd.foo workflows run additional pull request checks when their respective paths change.

### Run the Go tests in a container

Use the container runner on shared workspaces. It runs the Go suite on SQLite and PostgreSQL 17 and removes its containers, network and volumes on exit. It requires Docker and Python 3. Use `task test` for both Go suites and the TypeScript tests, or run just the PostgreSQL suite or a single Go package:

```sh
task test
task test:container -- --suite postgres
task test:container -- ./pkg/git
```

Put runner options before a second `--` and Go test arguments after it:

```sh
task test:container -- --suite postgres -- ./pkg/db/...
```

## Write a change intent

Use [Intentional's change-intent workflow](https://wyrd.foo/docs/intentional/usage/#declare-an-intent) for changes that need release notes or a version bump. In the add step, pass a release unit and bump as `UNIT:BUMP`, and explain what changed for users in the message. Repeat the release-unit option when the change affects multiple units.

- `gelato` for the server and container image
- `gelato-messages` for the npm package
- `gelato-docs` for the published documentation

Use `major` for a breaking change, `minor` for a new capability, and `patch` for a fix. Before 1.0.0, a `major` intent advances to the next minor version and `minor` or `patch` advances to the next patch version. For example, from 0.4.2 a `major` intent yields 0.5.0 and a `minor` or `patch` intent yields 0.4.3.

Review the generated Markdown under [`.intentional/intents/`](.intentional/intents/) and commit it with the change. Intentional updates the projected versions during release.

## Cut a release

Use [Intentional's release workflow](https://wyrd.foo/docs/intentional/usage/#preview-the-plan) from an approved source on `main` with the full tag history.

1. Check the pending intents and save the release plan before applying it. Keep the plan file outside the checkout so you can use the same plan to create the tags.
2. Preview and apply the release. Review the versions, changelogs, and consumed intents against the plan. Run `task check` and land the resulting release commit on `main`.
3. At the landed commit, give Intentional the saved plan to create the annotated tags. Before pushing them, check that commit from a wyrd.foo checkout with `task validate:repo -- <gelato checkout> --ref <release SHA>`. It exits 0. Leave `--strict` off. When the plan releases `gelato`, a warning that the new server version's GitHub Release is missing is expected.
4. Push every identity tag from that plan in one `git push`. The names are `gelato@<version>`, `gelato-messages@<version>`, and `gelato-docs@<version>` for whichever units are releasing. One push is required because the Release workflow runs `intentional verify`, and that check needs every identity tag from the plan on the remote when the workflow fetches.
5. Check the **Release** workflow for the tags you pushed.

   - `gelato` publishes the image to GHCR, then creates the server's GitHub Release.
   - `gelato-messages` publishes the package to npmjs through trusted publishing, then creates the package's GitHub Release.
   - `gelato-docs` is a tag-only release. Successful server and docs release runs trigger **Publish to wyrd.foo** for the tagged commit.

6. Check the same commit again from a wyrd.foo checkout with `task validate:repo -- <gelato checkout> --ref <release SHA> --strict`. It exits 0. Leave `--offline` off. The check uses the GitHub Release for the server version recorded in that commit, and it does not wait. When the plan releases `gelato`, run the check after the workflow publishes that Release. When the plan releases only docs or npm, that Release is the one already published for the server version in the commit.

To republish the documentation, open **Actions**, select **Publish to wyrd.foo**, and run it from `main`. Set `ref` to a `gelato@<version>` tag, a `gelato-docs@<version>` tag, or a full commit SHA on `main`. To feature Gelato on the wyrd.foo front page, enable `feature` and optionally set `feature-product`, `feature-days`, and `feature-reason`.
