#!/bin/sh
# Fills the demo server with synthetic repositories for the recording.
#
# docs/demo/record.sh runs this in the seed container of docs/demo/compose.yml,
# on the demo stack's network. /keys holds a throwaway admin key and its
# OpenBao-signed certificate. Everything here is made up: the people, the
# shop and its code.
set -eu

apk add --no-cache --quiet git openssh-client

ssh_command="ssh -i /keys/id_ed25519 -o IdentitiesOnly=yes -o BatchMode=yes"
ssh_command="$ssh_command -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR"
export GIT_SSH_COMMAND="$ssh_command"
server=ssh://gelato:23231

gelato() {
	$ssh_command -p 23231 gelato "$@"
}

now=$(date +%s)

# commit AUTHOR AGE MESSAGE: commits everything staged as AUTHOR ("Name
# <email>"), AGE seconds ago.
commit() {
	name=${1% <*}
	email=${1#*<}
	email=${email%>}
	when="@$((now - $2)) +0000"
	GIT_AUTHOR_NAME=$name GIT_AUTHOR_EMAIL=$email GIT_AUTHOR_DATE=$when \
		GIT_COMMITTER_NAME=$name GIT_COMMITTER_EMAIL=$email GIT_COMMITTER_DATE=$when \
		git commit --quiet --no-gpg-sign --message "$3"
}

ada="Ada Example <ada@example.com>"
sam="Sam Example <sam@example.com>"
hour=3600
day=86400

# The server takes the command line as one string, so quote values with spaces.
gelato repo create platform/api -n "'Platform API'" -d "'Orders API for the demo gelato shop'"
gelato repo create platform/web -n "'Storefront'" -d "'Web storefront for the demo gelato shop'"
gelato repo create ops/runbooks -n "'Runbooks'" -d "'What to do when the shop pages you'"

work=$(mktemp -d)

# platform/api: a small Go service with some history and a release tag.
mkdir "$work/api"
cd "$work/api"
git init --quiet --initial-branch=main

cat >go.mod <<'EOF'
module example.com/platform/api

go 1.25
EOF
cat >main.go <<'EOF'
package main

import (
	"log"
	"net/http"
)

func main() {
	http.HandleFunc("GET /healthz", healthz)

	log.Println("listening on :8080")
	log.Fatal(http.ListenAndServe(":8080", nil))
}

func healthz(w http.ResponseWriter, _ *http.Request) {
	_, _ = w.Write([]byte("ok\n"))
}
EOF
git add .
commit "$sam" $((12 * day)) "Start the orders API"

cat >orders.go <<'EOF'
package main

import (
	"encoding/json"
	"net/http"
)

// Order is one order from the shop's counter.
type Order struct {
	ID     string `json:"id"`
	Flavor string `json:"flavor"`
	Scoops int    `json:"scoops"`
}

var orders = []Order{
	{ID: "A-1001", Flavor: "pistachio", Scoops: 2},
	{ID: "A-1002", Flavor: "stracciatella", Scoops: 1},
	{ID: "A-1003", Flavor: "hazelnut", Scoops: 3},
}

func listOrders(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(orders)
}
EOF
cat >main.go <<'EOF'
package main

import (
	"log"
	"net/http"
)

func main() {
	http.HandleFunc("GET /healthz", healthz)
	http.HandleFunc("GET /orders", listOrders)

	log.Println("listening on :8080")
	log.Fatal(http.ListenAndServe(":8080", nil))
}

func healthz(w http.ResponseWriter, _ *http.Request) {
	_, _ = w.Write([]byte("ok\n"))
}
EOF
git add .
commit "$ada" $((5 * day)) "List the open orders"

cat >README.md <<'EOF'
# Platform API

The orders API behind the demo gelato shop.

## Endpoints

| Method | Path       | Returns                  |
| ------ | ---------- | ------------------------ |
| GET    | `/healthz` | `ok` while it is serving |
| GET    | `/orders`  | the open orders, as JSON |

## Run it

```sh
go run .
curl localhost:8080/orders
```
EOF
git add .
commit "$ada" $((3 * hour)) "Document the endpoints"
git tag 0.1.0

git push --quiet "$server/platform/api" main 0.1.0

# platform/web and ops/runbooks: a README each, so the list has neighbours.
mkdir "$work/web"
cd "$work/web"
git init --quiet --initial-branch=main
cat >README.md <<'EOF'
# Storefront

The web storefront for the demo gelato shop. It reads orders from
`platform/api`.
EOF
git add .
commit "$sam" $((2 * day)) "Describe the storefront"
git push --quiet "$server/platform/web" main

mkdir "$work/runbooks"
cd "$work/runbooks"
git init --quiet --initial-branch=main
cat >README.md <<'EOF'
# Runbooks

What to do when the demo gelato shop pages you.

- [The orders API is down](orders-api-down.md)
EOF
cat >orders-api-down.md <<'EOF'
# The orders API is down

1. Check `GET /healthz` on `platform/api`.
2. Read the last deploy in its commit log.
3. Roll back to the last tag if the deploy is the cause.
EOF
git add .
commit "$sam" $((8 * day)) "Write the first runbook"
git push --quiet "$server/ops/runbooks" main

gelato repo list
