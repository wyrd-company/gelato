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

`task check` includes the Go suite on SQLite and PostgreSQL 17. The [`ci` workflow](.github/workflows/ci.yml) runs the SQLite suite on the hosted runner and the PostgreSQL suite in a separate job backed by a PostgreSQL 17 service container. A failure in either job fails CI. The dependency audit, **Rehearse the release builds**, and **Publish to wyrd.foo** workflows run additional pull request checks when their respective paths change.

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

[Intentional Release](https://intentional.foo/docs/release/release-chain/) versions, builds, tests, and publishes Gelato in GitHub Actions. You merge one pull request to release. Do not create or push version tags by hand.

1. Merge pull requests with change intents into `main`. After `ci` passes there, the **Version** workflow ([`version.yml`](.github/workflows/version.yml)) opens or updates a release pull request from `intentional-release/next`. It applies the pending intents to the versions and changelogs.
2. Review the versions and changelogs in the release pull request. GitHub holds its checks until someone with write access selects **Approve workflows to run**. Merge it when the checks pass and you want to release.
3. After `ci` passes for the merged commit, **Version** creates the tags and starts the **Release** workflow ([`release.yml`](.github/workflows/release.yml)). No further approval is needed. **Release** builds the candidates, smoke tests them, and publishes whichever units are releasing:

   - `gelato` moves the tested image digest to its version tag on GHCR, and for a stable version also to `<major>.<minor>`, `latest`, and, from 1.0.0, `<major>`. It then publishes the server's GitHub Release and, once that is public, the documentation.
   - `gelato-messages` publishes the package to npmjs through trusted publishing, then publishes the package's GitHub Release.
   - `gelato-docs` publishes the documentation to wyrd.foo. When the docs ship on their own or with `gelato-messages`, the chain then publishes a GitHub Release under the docs tag. It carries the docs changelog notes and, when messages ships alongside it, the messages notes and npm tarball. In a release that also carries `gelato`, the documentation is published once, after the server's GitHub Release.

4. Check that the **Release** run succeeds. If a job fails, fix the cause and select **Re-run failed jobs** in that run. If the fix needs a new commit, run **Abandon release** from `main` with the version tag, then ship a newer version. See [Recover a release](https://intentional.foo/docs/release/recover-standalone/).

One release runs at a time. Intents that land during a release wait for the next one.

To republish the documentation, open **Actions**, select **Publish to wyrd.foo**, and run it from `main`. Set `ref` to a `gelato@<version>` tag, a `gelato-docs@<version>` tag, or a full commit SHA on `main`. To feature Gelato on the wyrd.foo front page, enable `feature` and optionally set `feature-product`, `feature-days`, and `feature-reason`.

### Change the release workflows

The [release chain template](https://github.com/wyrd-company/intentional-release#adopting-the-release-chain-template) writes the files listed in [`.toha.json`](.toha.json). Do not edit them by hand. To take a newer template, run this with Toha 0.6.0 or later. Add `--reanswer` to change the recorded answers.

```sh
toha apply gh:wyrd-company/intentional-release#templates/release-chain . --update
```

The build and smoke test actions (`build-image`, `smoke-image`, and `build-npm` under [`.github/actions/`](.github/actions/)) and the release hooks ([`github-release.yml`](.github/workflows/github-release.yml) and [`publish-docs.yml`](.github/workflows/publish-docs.yml)) are Gelato's own. **Rehearse the release builds** runs the actions on pull requests that change them, without publishing.
