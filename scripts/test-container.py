#!/usr/bin/env python3
"""Run Gelato's Go test suites in containers, never on the host.

One run starts a private Docker network and a PostgreSQL 17 server on it, then
runs `go test` in a Go container twice: once on SQLite, the default database
driver, and once on PostgreSQL. The network, the containers and PostgreSQL's
data are removed when the run ends, whether it passes, fails, times out or is
interrupted. Only the images and the Go module and build cache are kept
between runs.

Run it with `task test:container`. See CONTRIBUTING.md, "Run the Go tests in a container".
"""
import hashlib
import os
import re
import secrets
import shlex
import shutil
import signal
import subprocess
import sys
import tempfile
import time
from pathlib import Path

USAGE = """\
Usage: task test:container -- [options] [--] [go-test-arguments]
       scripts/test-container.py [options] [--] [go-test-arguments]

Runner options come first; the first other argument, or --, ends them. The rest
goes to `go test` unchanged and in order, so give the packages there:
`./pkg/git -run TestLFS -count=5`.
With no go test arguments, the packages are ./... . Results are never cached
(GOFLAGS carries -count=1; an explicit -count overrides it).

Options:
  --suite sqlite|postgres|all   The suite to run (default: all)
  --timeout DURATION            Limit for each suite's Go container, such as 90s,
                                20m or 1h (default: 30m). At the limit the
                                tests get TERM and, 10 seconds later, KILL, so a
                                suite ends at most 10 seconds after it. Use this
                                option, not go test's -timeout, which is refused.
                                Building the images and starting PostgreSQL are
                                outside the limit.
  --pids-limit N                Processes allowed in each container (default: 4096)
  -h, --help                    Show this help

Environment:
  GELATO_TEST_CACHE   Directory for the Go module and build cache, owned by you
                      (default: ~/.cache/gelato-test-container)
  GELATO_TEST_GITHUB_IMPORT
                     Set to 1 to also run the live GitHub import smoke test.
  DOCKER              The docker command (default: docker)
"""

# Every resource a run creates carries this label, with the run's id as its
# value, so a run removes only its own.
LABEL = "dev.wyrd.gelato.test-container"

# Seconds between TERM and KILL when a suite reaches its limit.
GRACE = 10

ROOT = Path(__file__).resolve().parent.parent
DOCKER = os.environ.get("DOCKER", "docker")


class Interrupted(BaseException):
    """A signal asked the run to stop."""

    def __init__(self, signum):
        super().__init__(signum)
        self.signum = signum


def die(message):
    sys.exit(f"test-container: {message}")


def seconds(duration):
    match = re.fullmatch(r"([0-9]+)([smh])", duration)
    if not match:
        die(f"invalid timeout {duration!r}: use a positive number and s, m or h")
    total = int(match[1]) * {"s": 1, "m": 60, "h": 3600}[match[2]]
    if total < 1:
        die(f"invalid timeout {duration!r}: the limit must be positive, or the tests would have none")
    return total


def parse(args):
    """Split the arguments into the runner's options and go test's arguments.
    Options end at the first argument that is not one, or at --; the rest are
    go test's, kept exactly as given."""
    options = {"suite": "all", "timeout": "30m", "pids_limit": "4096"}
    args = list(args)
    while args:
        arg = args[0]
        name, equals, value = arg.partition("=")
        if arg in ("-h", "--help"):
            sys.stdout.write(USAGE)
            sys.exit(0)
        if arg == "--":
            args.pop(0)
            break
        if name not in ("--suite", "--timeout", "--pids-limit"):
            break
        args.pop(0)
        if not equals:
            if not args:
                die(f"{name} needs a value")
            value = args.pop(0)
        options[name[2:].replace("-", "_")] = value
    if options["suite"] not in ("all", "sqlite", "postgres"):
        die(f"--suite must be sqlite, postgres or all, not {options['suite']!r}")
    if not options["pids_limit"].isdigit() or int(options["pids_limit"]) < 1:
        die(f"invalid --pids-limit {options['pids_limit']!r}: use a positive whole number")
    for arg in args:
        if re.fullmatch(r"-{1,2}(test\.)?timeout(=.*)?", arg):
            die("use the runner's --timeout, not go test's -timeout")
    return options, args or ["./..."]


def docker(*args, **kwargs):
    return subprocess.run([DOCKER, *args], text=True, **kwargs)


def docker_out(*args):
    result = docker(*args, capture_output=True)
    return result.stdout.split() if result.returncode == 0 else []


class Run:
    def __init__(self, options, go_args):
        self.options = options
        self.go_args = go_args
        self.id = f"{int(time.time())}-{os.getpid()}-{secrets.token_hex(2)}"
        self.network = f"gelato-test-{self.id}"
        self.postgres = f"gelato-test-{self.id}-pg"
        self.scratch = Path(tempfile.mkdtemp(prefix="gelato-test."))
        self.uid, self.gid = os.getuid(), os.getgid()
        cache = os.environ.get("GELATO_TEST_CACHE") or str(
            Path(os.environ.get("XDG_CACHE_HOME") or Path.home() / ".cache") / "gelato-test-container"
        )
        self.cache = Path(cache)
        self.children = []
        self.runner_image = self.postgres_image = ""

    def cleanup(self):
        """Remove every container, network and volume of this run. Signals wait
        until it is done."""
        masked = {s: signal.signal(s, signal.SIG_IGN) for s in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP)}
        try:
            for child in self.children:
                if child.poll() is None:
                    child.terminate()
            selector = f"label={LABEL}={self.id}"
            containers = docker_out("ps", "-aq", "--filter", selector)
            if containers:
                docker("rm", "-f", "-v", *containers, capture_output=True)
            docker("network", "rm", self.network, capture_output=True)
            volumes = docker_out("volume", "ls", "-q", "--filter", selector)
            if volumes:
                docker("volume", "rm", "-f", *volumes, capture_output=True)
            shutil.rmtree(self.scratch, ignore_errors=True)
        finally:
            for s, handler in masked.items():
                signal.signal(s, handler)

    def build_images(self):
        """Build the images unless they exist; the Dockerfile's hash is their tag."""
        context = ROOT / "scripts" / "test-container"
        digest = hashlib.sha256((context / "Dockerfile").read_bytes()).hexdigest()[:12]
        self.runner_image = f"gelato-test-runner:{digest}"
        self.postgres_image = f"gelato-test-postgres:{digest}"
        for target, image in (("runner", self.runner_image), ("postgres", self.postgres_image)):
            if docker("image", "inspect", image, capture_output=True).returncode == 0:
                continue
            print(f"test-container: building {image}", flush=True)
            built = docker("build", "--quiet", "--target", target, "--tag", image, str(context), stdout=subprocess.DEVNULL)
            if built.returncode:
                die(f"building {image} failed")

    def start_postgres(self):
        """PostgreSQL's data lives in memory, so no volume outlives the run: the
        image declares /var/lib/postgresql/data as a volume and the tmpfs replaces
        it. max_connections is raised because the full suite opens far more than
        the default 100."""
        started = docker(
            "run", "-d", "--name", self.postgres, "--label", f"{LABEL}={self.id}",
            "--network", self.network,
            "--pids-limit", self.options["pids_limit"],
            "--tmpfs", "/var/lib/postgresql/data:rw,size=2g",
            "-e", "POSTGRES_PASSWORD=gelato",
            self.postgres_image,
            "postgres", "-c", "max_connections=1000", "-c", "fsync=off", "-c", "synchronous_commit=off",
            stdout=subprocess.DEVNULL,
        )  # fmt: skip
        if started.returncode:
            die("starting PostgreSQL failed")
        for _ in range(60):
            if docker("exec", self.postgres, "pg_isready", "-U", "postgres", "-h", "127.0.0.1", capture_output=True).returncode == 0:
                return
            running = docker("inspect", "-f", "{{.State.Running}}", self.postgres, capture_output=True)
            if running.stdout.strip() != "true":
                break
            time.sleep(1)
        docker("logs", "--tail", "20", self.postgres)
        die("PostgreSQL did not become ready")

    def go_test(self, name, *extra):
        """Run go test in a Go container and return its exit status."""
        limit = seconds(self.options["timeout"])
        (self.scratch / "passwd").write_text(
            f"root:x:0:0:root:/root:/bin/sh\ngelato:x:{self.uid}:{self.gid}:gelato:/tmp/home:/bin/bash\n"
        )
        (self.scratch / "group").write_text(f"root:x:0:\ngelato:x:{self.gid}:\n")
        command = [
            DOCKER, "run", "--rm", "--init", "--name", f"gelato-test-{self.id}-{name}",
            "--label", f"{LABEL}={self.id}",
            "--network", self.network,
            # The container runs as you, so what it writes is yours; the passwd
            # entry keeps ssh and git from failing on an unknown uid.
            "--user", f"{self.uid}:{self.gid}",
            "--pids-limit", self.options["pids_limit"], "--ulimit", "nproc=-1",
            "-v", f"{ROOT}:/src:ro",
            "-v", f"{self.cache}/go-build:/cache/go-build",
            "-v", f"{self.cache}/go-mod:/cache/go-mod",
            "-v", f"{self.scratch}/passwd:/etc/passwd:ro",
            "-v", f"{self.scratch}/group:/etc/group:ro",
            "-w", "/src",
            "-e", "HOME=/tmp/home",
            "-e", "GOCACHE=/cache/go-build",
            "-e", "GOMODCACHE=/cache/go-mod",
            "-e", f"GOFLAGS=-buildvcs=false -count=1 -timeout={limit}s",
            "-e", "GELATO_OPENBAO_ENABLED=false",
            "-e", "GELATO_NATS_ENABLED=false",
            "-e", "GELATO_TEST_GITHUB_IMPORT",
            *extra,
            self.runner_image,
            "bash", "-c", 'mkdir -p "$HOME" && exec timeout -k "$0" "$1" go test "${@:2}"',
            f"{GRACE}s", f"{limit}s", *self.go_args,
        ]  # fmt: skip
        child = subprocess.Popen(command)
        self.children.append(child)
        return child.wait()

    def execute(self):
        suite = self.options["suite"]
        for sub in ("go-build", "go-mod"):
            (self.cache / sub).mkdir(parents=True, exist_ok=True)
        self.build_images()
        print(
            f"test-container: run {self.id} (if killed hard, remove its resources with: "
            f"docker ps -aq --filter label={LABEL}={self.id} | xargs docker rm -fv; "
            f"docker network rm {self.network})",
            flush=True,
        )
        created = docker("network", "create", "--label", f"{LABEL}={self.id}", self.network, stdout=subprocess.DEVNULL)
        if created.returncode:
            die("creating the Docker network failed")
        if suite != "sqlite":
            self.start_postgres()
        results = {}
        what = shlex.join(self.go_args)
        if suite != "postgres":
            print(f"test-container: SQLite suite: go test {what}", flush=True)
            results["sqlite"] = self.go_test("sqlite")
        if suite != "sqlite":
            print(f"test-container: PostgreSQL 17 suite: go test {what}", flush=True)
            dsn = f"postgres://postgres:gelato@{self.postgres}:5432/postgres?sslmode=disable"
            results["postgres"] = self.go_test(
                "postgres", "-e", "GELATO_DB_DRIVER=postgres", "-e", f"GELATO_DB_DATA_SOURCE={dsn}"
            )
        for name, status in results.items():
            print(f"test-container: {name}: {'pass' if status == 0 else f'FAIL (exit {status})'}", flush=True)
        return 0 if all(status == 0 for status in results.values()) else 1


def main():
    options, go_args = parse(sys.argv[1:])
    seconds(options["timeout"])
    if shutil.which(DOCKER) is None:
        die(f"{DOCKER} not found; set DOCKER to the docker command")
    if docker("info", capture_output=True).returncode:
        die("cannot reach the Docker engine: is it running, and may you use it?")

    def interrupted(signum, _frame):
        raise Interrupted(signum)

    for s in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
        signal.signal(s, interrupted)
    run = Run(options, go_args)
    try:
        return run.execute()
    except Interrupted as stop:
        print(f"test-container: interrupted by signal {stop.signum}; cleaning up", file=sys.stderr, flush=True)
        return 128 + stop.signum
    finally:
        run.cleanup()


if __name__ == "__main__":
    sys.exit(main())
