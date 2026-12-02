#!/usr/bin/env bash
# Records one of the GIFs in docs/user/assets/ from its tape in docs/demo/:
#
#   record.sh            demo.tape: Gelato refuses a plain SSH key, OpenBao
#                        signs the key, and the certificate opens Gelato's
#                        terminal UI on a repository (`task demo`).
#   record.sh tutorial   tutorial.tape: the tutorial's steps, from making a
#                        key to the refused read-only push (`task demo:tutorial`).
#
# Run it from anywhere in the repository. Everything runs in Docker. It starts
# the demo stack in docker-compose.yml as its own Compose project, with no
# published ports. Then it runs the recorder from docs/demo/compose.yml, which
# prepares the server and records the tape with pinned tools
# (docs/demo/Dockerfile). The stack and its volumes are removed afterwards,
# whether the recording succeeds or fails. docs/demo/README.md lists what it
# needs.
set -euo pipefail

repository=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)

GELATO_DEMO_TAPE=${1:-demo}
case $GELATO_DEMO_TAPE in
demo | tutorial) ;;
*)
	echo "usage: record.sh [tutorial]" >&2
	exit 2
	;;
esac
export GELATO_DEMO_TAPE

compose=(docker compose --project-name gelato-demo --project-directory "$repository"
	--file "$repository/docker-compose.yml" --file "$repository/docs/demo/compose.yml"
	--profile demo)

if ! docker compose version >/dev/null 2>&1; then
	echo "record.sh needs Docker with Compose; see docs/demo/README.md" >&2
	exit 1
fi

cleanup() {
	"${compose[@]}" down --volumes --remove-orphans >/dev/null 2>&1 || true
}
trap cleanup EXIT

# The recorder hands the GIF to the user running this script.
GELATO_DEMO_OWNER="$(id -u):$(id -g)"
export GELATO_DEMO_OWNER

echo "Building the recorder and starting the demo stack"
# A run that was interrupted can leave its stack behind.
"${compose[@]}" down --volumes --remove-orphans >/dev/null 2>&1
"${compose[@]}" build --quiet recorder gelato
"${compose[@]}" up --detach --quiet-pull nats openbao openbao-setup gelato

"${compose[@]}" run --rm --no-deps recorder
echo "Recorded $repository/docs/user/assets/$GELATO_DEMO_TAPE.gif"
