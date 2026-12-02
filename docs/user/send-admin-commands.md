---
title: Send an admin command over NATS
product: gelato
order: 30
---

A service can create, rename, branch and tag Gelato repositories by sending admin commands over NATS. This guide writes a Go program that creates a repository with the Go message package, `github.com/wyrd-company/gelato/pkg/messages`. The [NATS message reference](reference/nats-message-reference.md#admin-commands) describes every action, and the TypeScript package, `@wyrd-company/gelato-messages`, has the same types and helpers.

You need:

- a Gelato server with NATS turned on, as in [Run Gelato with OpenBao certificates](run-gelato-with-openbao.md#connect-it-to-nats);
- an Ed25519 SSH key for the service, with an OpenBao-signed SSH certificate that has a server administrator principal, such as `role:admin`. This guide reads them from `~/.ssh/gelato-admin` and `~/.ssh/gelato-admin-cert.pub`.

## Add the packages

In your Go module, add the message package, the NATS client and the SSH package that signs:

```bash
go get github.com/wyrd-company/gelato/pkg/messages@main github.com/nats-io/nats.go golang.org/x/crypto/ssh
```

Gelato's releases carry no Go module version tags, so Go finds the package on the `main` branch, as a pseudo-version.

## Sign and send the command

Gelato acts on a command only when it is signed with the key of a certificate that OpenBao signed. The program builds the request as JSON, signs those exact bytes with the key, and puts the JSON, the signature and the certificate in an admin envelope, which it sends as a NATS request:

```go
// Command create-repository asks Gelato to create a repository over NATS.
package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/wyrd-company/gelato/pkg/messages"
	"golang.org/x/crypto/ssh"
)

const (
	natsURL       = "nats://localhost:4222" // the NATS server Gelato uses
	subjectPrefix = "gelato"                // Gelato's nats.subject_prefix
)

func main() {
	home, err := os.UserHomeDir()
	check(err)
	keyFile := filepath.Join(home, ".ssh", "gelato-admin")

	// The key that signs the command, and its OpenBao-signed certificate.
	key, err := os.ReadFile(keyFile)
	check(err)
	signer, err := ssh.ParsePrivateKey(key)
	check(err)
	cert, err := os.ReadFile(keyFile + "-cert.pub")
	check(err)

	// The command's payload: the JSON bytes the signature covers.
	payload, err := json.Marshal(messages.RepoCreateRequest{
		AdminRequestBase: messages.AdminRequestBase{
			RequestID: rand.Text(),
			Action:    messages.ActionRepoCreate,
			Timestamp: time.Now().UTC(),
		},
		Repository:  "platform/api",
		ProjectName: "Platform API",
	})
	check(err)
	sig, err := signer.Sign(rand.Reader, payload)
	check(err)

	// The admin envelope carries the payload, its signature and the certificate.
	body, err := messages.Marshal(messages.AdminEnvelope{
		Payload:     payload,
		Signature:   messages.SSHSignature{Format: sig.Format, Blob: sig.Blob, Rest: sig.Rest},
		Certificate: string(cert),
	})
	check(err)

	nc, err := nats.Connect(natsURL)
	check(err)
	defer nc.Close()

	msg := nats.NewMsg(messages.AdminSubject(subjectPrefix, messages.ActionRepoCreate))
	msg.Header.Set(messages.HeaderContentType, messages.MediaTypeMessagePack)
	msg.Data = body
	reply, err := nc.RequestMsg(msg, 10*time.Second)
	check(err)

	var resp messages.AdminResponse
	check(messages.Unmarshal(reply.Data, &resp))
	if !resp.OK {
		log.Fatalf("Gelato refused the command: %s", resp.Error)
	}
	fmt.Printf("created: %v\n", resp.Result)
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
```

Set `natsURL` to your NATS server, and `subjectPrefix` to the server's [`nats.subject_prefix`](reference/configuration-reference.md#natssubject_prefix) if it is not `gelato`. Each command needs a new `requestId`, and a `timestamp` within [`nats.request_max_skew`](reference/configuration-reference.md#natsrequest_max_skew) of the server's clock, five minutes by default.

## Run it

```bash
go run .
```

Gelato answers with an admin response, which the program prints:

```text
created: map[projectName:Platform API repository:platform/api]
```

When Gelato refuses a command, the response says why, and the program stops with it:

| Response error | What to change |
| --- | --- |
| `repository already exists` | The path is taken: choose another `repository`. |
| `admin principal is required` | The certificate has no server administrator principal: have OpenBao sign the key with one, such as `role:admin`. |
| `verify certificate: ...` | OpenBao did not sign the certificate with the authority Gelato trusts, or it has expired: sign the key again. |
| `payload timestamp is outside the allowed skew` | The clocks of the program's machine and the server differ: synchronise them. |
| `payload action does not match the subject` | The command went to another action's subject: send it to `messages.AdminSubject(subjectPrefix, <its action>)`. |

When no Gelato server listens on the subject, the request fails at once with `nats: no responders available for request`: check that the server has NATS turned on, and the URL and prefix.

## Send other commands

`repo.rename`, `repo.branch` and `repo.tag` work the same way: build a `RepoRenameRequest`, `RepoBranchRequest` or `RepoTagRequest` with its action, and send it to its action's subject. Their fields and results are in the [NATS message reference](reference/nats-message-reference.md#admin-commands). [How admin commands and repository events work](admin-commands-and-events.md) explains how Gelato checks a command.
