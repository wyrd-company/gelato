#!/usr/bin/env bash
# Records docs/user/assets/demo.gif: Gelato refuses a plain SSH key, OpenBao
# signs the key, and the certificate opens Gelato's terminal UI on a
# repository. Run it from anywhere in the repository with `task demo`.
#
# It starts the demo stack in docker-compose.yml as its own Compose project,
# fills it with the synthetic repositories in seed.sh, records demo.tape with
# VHS, and removes the stack, its volumes and every key it made, whether the
# recording succeeds or fails. docs/demo/README.md lists what it needs.
set -euo pipefail

repository=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
demo=$repository/docs/demo
output=$repository/docs/user/assets/demo.gif

compose=(docker compose --project-name gelato-demo --project-directory "$repository"
	--file "$repository/docker-compose.yml" --file "$demo/compose.yml" --profile demo)
# The host ports docker-compose.yml publishes.
ports=(4222 8222 8200 23231 23232 23233 9418)

for tool in docker ssh ssh-keygen ssh-keyscan bao vhs; do
	if ! command -v "$tool" >/dev/null; then
		echo "record.sh needs $tool; see docs/demo/README.md" >&2
		exit 1
	fi
done

work=$(mktemp -d "${TMPDIR:-/tmp}/gelato-demo.XXXXXXXX")
cleanup() {
	"${compose[@]}" down --volumes --remove-orphans >/dev/null 2>&1 || true
	rm -rf "$work"
}
trap cleanup EXIT

# The demo stack's OpenBao runs in dev mode with this root token.
export BAO_ADDR=http://localhost:8200 BAO_TOKEN=root
export GELATO_DEMO_KEYS=$work/admin GELATO_DEMO_HOME=$work/ada

# retry DESCRIPTION COMMAND...: runs COMMAND until it succeeds, for up to a
# minute.
retry() {
	local what=$1
	shift
	for _ in $(seq 1 120); do
		if "$@" >/dev/null 2>&1; then
			return 0
		fi
		sleep 0.5
	done
	echo "timed out waiting for $what" >&2
	return 1
}

echo "Starting the demo stack"
# A run that was interrupted can leave its stack behind.
"${compose[@]}" down --volumes --remove-orphans >/dev/null 2>&1
for port in "${ports[@]}"; do
	if (: <"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then
		echo "port $port is in use; stop what holds it, such as another demo stack, and run again" >&2
		exit 1
	fi
done
"${compose[@]}" up --detach --build --quiet-pull nats openbao openbao-setup gelato

mkdir -m 700 "$work/admin" "$work/ada"
retry "the OpenBao signing role" bao read ssh/roles/gelato

# A throwaway admin certificate for seed.sh, valid for the length of a run.
ssh-keygen -q -t ed25519 -N '' -C gelato-demo-admin -f "$work/admin/id_ed25519"
bao write -field=signed_key ssh/sign/gelato ttl=15m \
	public_key=@"$work/admin/id_ed25519.pub" \
	valid_principals=role:admin,user:demo-admin >"$work/admin/id_ed25519-cert.pub"

# The recorded user's key. demo.tape has OpenBao sign it on camera.
ssh-keygen -q -t ed25519 -N '' -C ada -f "$work/ada/id_ed25519"
cat >"$work/ada/ssh_config" <<EOF
Host localhost
  User ada
  IdentityFile $work/ada/id_ed25519
  IdentitiesOnly yes
  IdentityAgent none
  UserKnownHostsFile $work/ada/known_hosts
  StrictHostKeyChecking yes
EOF

# Gelato is ready once it accepts the admin certificate.
admin_ssh=(ssh -i "$work/admin/id_ed25519" -o IdentitiesOnly=yes -o IdentityAgent=none
	-o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null
	-o LogLevel=ERROR -p 23231 localhost)
retry "Gelato to accept the admin certificate" "${admin_ssh[@]}" repo list
ssh-keyscan -p 23231 localhost >"$work/ada/known_hosts" 2>/dev/null

echo "Seeding synthetic repositories"
"${compose[@]}" run --rm --no-deps seed

echo "Recording $output"
cd "$repository"
vhs "$demo/demo.tape"
echo "Recorded $output"
