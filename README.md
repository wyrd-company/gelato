# Gelato

A self-hosted Git server with OpenBao SSH certificate authentication and NATS administration.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/user/assets/logo-dark.svg">
  <img alt="Gelato logo" src="docs/user/assets/logo.svg" width="120">
</picture>

![A terminal session where OpenBao signs an SSH key and Gelato opens its repository browser using the signed certificate.](docs/user/assets/demo.gif)

## Features

- Use SSH certificates from OpenBao to sign in and grant access by repository.
- Serve Git over SSH, HTTP, or the Git daemon, store large files with Git LFS, and browse repositories in the terminal.
- Manage repositories with signed NATS commands and subscribe to repository events. Go and TypeScript packages provide message types.
- Import existing repositories, refresh mirrors on a schedule, and optionally push changed refs back to their remotes. For a mirror, Gelato force-pushes each changed ref.

[Read the Gelato documentation](https://wyrd.foo/docs/gelato/).

## Install

**Container image**

```sh
docker pull ghcr.io/wyrd-company/gelato:latest
```

**Server from Go source**

Install [Go](https://go.dev/doc/install) at the version in [go.mod](go.mod) or later, and have Git on your PATH.

```sh
go install github.com/wyrd-company/gelato/cmd/soft@main
```

Go installs the executable as `soft`. Add Go’s binary directory to your PATH and start the server with `soft serve`.

**TypeScript message package**

```sh
npm install @wyrd-company/gelato-messages
```

## Quickstart

Use Docker with Compose, Git, and the OpenSSH client to start a local demo and create a repository with an OpenBao-signed SSH certificate. Run the stack on your own machine. It uses OpenBao development mode.

```sh
demo_dir=$(mktemp -d)
git clone https://github.com/wyrd-company/gelato.git "$demo_dir/gelato"
cd "$demo_dir/gelato"
docker compose up --build --detach --wait

ssh-keygen -q -t ed25519 -N '' -f "$demo_dir/demo"
docker compose exec -T openbao bao write -field=signed_key ssh/sign/gelato \
  public_key=- valid_principals=user:demo,access-level:write \
  < "$demo_dir/demo.pub" > "$demo_dir/demo-cert.pub"

ssh -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new \
  -o "UserKnownHostsFile=$demo_dir/known_hosts" \
  -i "$demo_dir/demo" -p 23231 demo@localhost repo create hello
```

Gelato prints the clone URL and confirms that it created the repository.

```text
ssh://localhost:23231/hello.git
Created repository hello
```

Follow [the full tutorial](https://wyrd.foo/docs/gelato/push-your-first-repository/) to clone a repository, push a commit, and try a read-only certificate.

When you're done, remove the demo stack and its data.

```sh
docker compose down --volumes
cd "$HOME"
rm -rf "$demo_dir"
```

## Credits

Gelato is a fork of [Charm Soft Serve](https://github.com/charmbracelet/soft-serve). It uses [OpenBao](https://openbao.org/) to issue SSH certificates and [NATS](https://nats.io/) for administration and events.
