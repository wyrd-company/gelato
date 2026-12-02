#!/usr/bin/env bash
# Runs in the recorder container of docs/demo/compose.yml, started by
# docs/demo/record.sh. The container shares Gelato's network namespace, so
# localhost:23231 is Gelato. It records the tape GELATO_DEMO_TAPE names into
# docs/user/assets/<tape>.gif and gives the GIF to GELATO_DEMO_OWNER:
#
# - demo: makes throwaway keys, seeds the server with seed.sh, and records
#   demo.tape;
# - tutorial: prepares the tutorial's folder and SSH configuration, as the
#   tutorial's first steps leave them, and Git's user name and email, and
#   records tutorial.tape.
set -euo pipefail

work=$(mktemp -d)
mkdir -m 700 "$work/admin" "$work/ada"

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

# ssh_config USER DIR: writes DIR/ssh_config, which signs in as USER with the
# key in DIR and its certificate. Every SSH connection in the demo reads only
# such a file (ssh -F), never another SSH configuration, key or agent.
ssh_config() {
	cat >"$2/ssh_config" <<EOF
Host *
  User $1
  IdentityFile $2/id_ed25519
  IdentitiesOnly yes
  IdentityAgent none
  UserKnownHostsFile $work/known_hosts
  GlobalKnownHostsFile /dev/null
  StrictHostKeyChecking yes
  PasswordAuthentication no
  KbdInteractiveAuthentication no
EOF
}

# known_hosts: records Gelato's host key, which every ssh_config trusts.
known_hosts() {
	ssh-keyscan -p 23231 localhost >"$work/known_hosts" 2>/dev/null && [ -s "$work/known_hosts" ]
}

echo "Waiting for Gelato"
retry "Gelato's SSH server" known_hosts
retry "the OpenBao signing role" bao read ssh/roles/gelato

# A throwaway admin certificate for seed.sh, valid for the length of a run.
ssh-keygen -q -t ed25519 -N '' -C gelato-demo-admin -f "$work/admin/id_ed25519"
bao write -field=signed_key ssh/sign/gelato ttl=15m \
	public_key=@"$work/admin/id_ed25519.pub" \
	valid_principals=role:admin,user:demo-admin >"$work/admin/id_ed25519-cert.pub"
ssh_config demo-admin "$work/admin"
export GELATO_DEMO_ADMIN_SSH_CONFIG=$work/admin/ssh_config

# Gelato is ready once it accepts the admin certificate.
retry "Gelato to accept the admin certificate" \
	ssh -F "$GELATO_DEMO_ADMIN_SSH_CONFIG" -o BatchMode=yes -p 23231 localhost repo list

case ${GELATO_DEMO_TAPE:-demo} in
demo)
	echo "Seeding synthetic repositories"
	sh /demo/seed.sh

	# The recorded user's key. demo.tape has OpenBao sign it on camera.
	ssh-keygen -q -t ed25519 -N '' -C ada -f "$work/ada/id_ed25519"
	ssh_config ada "$work/ada"
	export GELATO_DEMO_HOME=$work/ada
	;;
tutorial)
	# The state after the tutorial's "Start the demo stack" step, and the SSH
	# configuration its "Make a key" step writes, word for word. The tape
	# starts at that step's ssh-keygen. The recorder runs as root, so ~ is
	# /root for the shell and for ssh alike.
	mkdir -p ~/gelato-tutorial/gelato
	# The tutorial sets these in the clone; the recording leaves them out.
	git config --global user.name "Ada Example"
	git config --global user.email ada@example.com
	cat >~/gelato-tutorial/ssh_config <<'EOF'
Host gelato
  HostName localhost
  Port 23231
  User ada
  IdentityFile ~/gelato-tutorial/ada
  IdentitiesOnly yes
  StrictHostKeyChecking accept-new
  UserKnownHostsFile ~/gelato-tutorial/known_hosts
EOF
	;;
*)
	echo "unknown tape: $GELATO_DEMO_TAPE" >&2
	exit 2
	;;
esac

gif=docs/user/assets/$GELATO_DEMO_TAPE.gif
echo "Recording $gif"
cd /recording
vhs "/demo/$GELATO_DEMO_TAPE.tape"
chown "$GELATO_DEMO_OWNER" "$gif"
