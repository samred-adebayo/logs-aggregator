#!/usr/bin/env python3
"""Runs deploy/update.sh, unchanged, on a machine with Docker, and checks what it promises.

It starts from the last published release, installed with its setup.sh and its real images,
and updates to this commit's images, built as v99.0.0. v99.1.0 is this commit with a newer
format of the store. The stand-ins of test_setup.py are in front of docker, curl and sudo,
and three of its own in front of mv, df and date.

    python3 -u deploy/test_update.py

On a machine that is not a throw-away one, set TEST_PREFIX, as for test_guide.py. It needs
the network. The last release is the highest tag vX.Y.Z of origin, or LAST_RELEASE.
"""

import hashlib
import os
import re
import shutil
import signal
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time
from pathlib import Path

sys.dont_write_bytecode = True  # leave nothing beside the sources

import test_guide as guide
import test_setup as setup
from test_guide import APP, GO_IMAGE, IMAGE, LINUX, PROJECT, REPO, SUDO, Browser, check, inspect, run, wait_for
from test_setup import AGENT, BIN, HUB, PASSWORD, control, calls

SCRIPT = REPO / "deploy/update.sh"
HOME = guide.HOME
FOLDER = HOME / "my logs"  # the path has a space in it
COPY = FOLDER / "store-copy"
ENV = setup.ENV

HERE, NEWER = "v99.0.0", "v99.1.0"
HUB_WRONG, AGENT_WRONG, AGENT_DIES = "v99.2.0", "v99.3.0", "v99.4.0"
NEW_COMPOSE, NO_IMAGES, NO_SUCH = "v98.1.0", "v98.0.0", "v0.0.9"
NETWORK = f"{PROJECT}_link"

# What the script may use sudo for: measuring, making, replacing and reading the copy, and
# putting it back.
SUDO_USES = (
    r"^du -sk \S", r"^rm -rf .*/store-copy(\.new)?$", r"^mv .*/store-copy\.new .*/store-copy$",
    r"^docker compose -p \S+ cp -a ", r"^sh -c for f in logs\.db ", r"^od .*/logs\.db$",
)

# What the stand-ins for mv, df and date do, each only while its file is there.
MV = """#!/bin/sh
/bin/mv "$@" || exit
for last; do :; done
if [ -f "$HOME/kill-after-env" ] && [ "$last" = .env ]; then
    rm "$HOME/kill-after-env"
    kill -9 0
fi
"""
DF = """#!/bin/sh
[ -f "$HOME/df-free" ] || exec /bin/df "$@"
echo "Filesystem 1024-blocks Used Available Capacity Mounted on"
echo "disk 9999999 1 $(cat "$HOME/df-free") 1% /"
"""
DATE = """#!/bin/sh
[ -f "$HOME/fast-date" ] && [ "$*" = +%s ] || exec /bin/date "$@"
now=$(($(cat "$HOME/fast-date") + 100))
echo "$now" >"$HOME/fast-date"
echo "$now"
"""

lines = []  # what the test's app has printed, all of which the store must keep
serve = {}
here_compose = (REPO / "deploy/compose.yaml").read_text()


def git_tags():
    found = run("git", "ls-remote", "--tags", "--refs", "origin", cwd=REPO)
    return re.findall(r"refs/tags/(v\d+\.\d+\.\d+)$", found, re.M)


def last_release():
    if os.environ.get("LAST_RELEASE"):
        return os.environ["LAST_RELEASE"]
    tags = git_tags()
    check(tags != [], "origin has a released version")
    return max(tags, key=lambda tag: [int(n) for n in tag[1:].split(".")])


LAST = last_release()


def rules(**more):
    control(**{"serve": serve, "download": [LAST, "v0.1.0", "v0.1.1", NO_SUCH], "built": built, **more})


built = [HERE, NEWER, HUB_WRONG, AGENT_WRONG, AGENT_DIES]


# ---- running the script ----


def update(*args, env=ENV, cwd=None, **more):
    """Runs the script in the install folder, with no terminal at all."""
    rules(**more)
    r = subprocess.run(
        ["sh", "update.sh" if cwd is None else str(SCRIPT), *args], cwd=cwd or FOLDER, env=env,
        stdin=subprocess.DEVNULL, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        start_new_session=True, timeout=600,
    )
    guide.printed.append(r.stdout)
    return r.returncode, r.stdout


def succeeds(result, what, version):
    code, out = result
    check(code == 0 and f"logs-aggregator {version} runs" in out, what, out)
    runs(version)
    return out


def fails(result, says, what):
    code, out = result
    check(code != 0 and re.search(says, out) and "update.sh: " in out, what, out)
    return out


def printed_command(out):
    """The command the script printed to go on with, as arguments."""
    (line,) = re.findall(r"^    sh update\.sh (.+)$", out, re.M)
    return line.split()


# ---- looking at what is there ----


def env_version():
    return re.search(r"^LOGS_AGGREGATOR_VERSION=(\S+)", (FOLDER / ".env").read_text(), re.M)[1]


def runs(version):
    check(env_version() == version, f".env has {version}")
    for name in HUB, AGENT:
        found = inspect(name)
        check(found["State"]["Status"] == "running" and NETWORK in found["NetworkSettings"]["Networks"], f"{name} is up, in the network")
        check(found["Config"]["Image"].endswith(f":{version}"), f"{name} is of {version}")
    check(Browser().status("GET", "/api/containers") == 401, "/api/containers gives 401")


def ids():
    return run("docker", "ps", "-aq", "--no-trunc", "--filter", f"label=com.docker.compose.project={PROJECT}").split()


def snapshot():
    """Everything that a refusal must leave as it is."""
    return {
        "the folder": setup.tree(FOLDER),
        "the containers": [(i, inspect(i)["State"]["StartedAt"], inspect(i)["State"]["Status"]) for i in ids()],
        # A restore that was cut off may have left no volume.
        "the volumes": [
            run("docker", "volume", "inspect", "--format", "{{.CreatedAt}}", f"{PROJECT}_{v}-data", ok=False)
            for v in ("hub", "agent")
        ],
    }


def unchanged(before, what="and changes nothing"):
    after = snapshot()
    for name in before:
        check(after[name] == before[name], f"{what}: {name}", f"{before[name]}\n{after[name]}")


def file_of(path):
    return subprocess.run([*SUDO, "cat", str(path)], check=True, capture_output=True).stdout


def header(folder):
    """The store's format as the header of logs.db has it."""
    return int.from_bytes(file_of(folder / "logs.db")[60:64], "big")


def files_in(folder):
    names = run(*SUDO, "ls", "-A", str(folder)).split()
    return {name: hashlib.sha256(file_of(folder / name)).hexdigest() for name in names}


def wal_size(folder):
    return len(file_of(folder / "logs.db-wal")) if "logs.db-wal" in files_in(folder) else 0


def opened(folder, query):
    """Asks SQLite, on a copy of the copy: opening it may change it."""
    with tempfile.TemporaryDirectory() as tmp:
        for name in files_in(folder):
            Path(tmp, name).write_bytes(file_of(folder / name))
        db = sqlite3.connect(Path(tmp, "logs.db"))
        try:
            return db.execute(query).fetchall()
        finally:
            db.close()


def texts_in(folder):
    return [bytes(t).decode() for (t,) in opened(folder, "SELECT text FROM lines")]


def volume_to(name):
    """A copy of what is in the hub's volume, taken without starting anything."""
    target = HOME / name
    subprocess.run([*SUDO, "rm", "-rf", str(target)], check=True)
    run("docker", "compose", "cp", "hub:/data", str(target), cwd=FOLDER)
    return target


def volume_files():
    return run(
        "docker", "run", "--rm", "--name", f"{guide.PREFIX or 'test-'}volume", "-v", f"{PROJECT}_hub-data:/volume:ro",
        GO_IMAGE, "sh", "-c", "cd /volume && sha256sum *",
    )


def say():
    """A new line of the test's app, which is in the store before this returns."""
    text = f"line {len(lines)}"
    guide.say(text)
    lines.append(text)
    wait_for("the line is stored", lambda: text in stored())


def stored():
    browser = Browser()
    browser.log_in_quietly()
    return browser.texts()


def log_in_quietly(browser):
    assert browser.status("POST", "/api/login", {"password": PASSWORD}) == 200


Browser.log_in_quietly = log_in_quietly


def all_lines_there():
    guide.each_once(logged_in(), lines)


def logged_in():
    browser = Browser()
    browser.log_in_quietly()
    return browser


def compose(*args, version=None, ok=True):
    env = {**guide.ENV, **({"LOGS_AGGREGATOR_VERSION": version} if version else {})}
    r = subprocess.run(["docker", "compose", *args], cwd=FOLDER, env=env, capture_output=True, text=True, timeout=300)
    assert r.returncode == 0 or not ok, r.stdout + r.stderr


def disconnect():
    """The state that Docker 29 leaves after a failed start, made by hand on every version."""
    for name in HUB, AGENT:
        run("docker", "stop", name, ok=False)
        run("docker", "network", "disconnect", NETWORK, name, ok=False)


class TakenPort:
    def __enter__(self):
        self.socket = socket.socket()
        self.socket.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        self.socket.bind(("127.0.0.1", 7071))
        self.socket.listen()

    def __exit__(self, *_):
        self.socket.close()


def marker(name, content=None):
    path = HOME / name
    if content is None:
        path.unlink(missing_ok=True)
    else:
        path.write_text(content)


def to(version):
    """Brings the install to a version, going back with the copy where that needs one."""
    if (FOLDER / "store-copy.restoring").exists() or (env_version() == NEWER and version != NEWER):
        succeeds(update(version, "store-copy"), f"back to {version} with the copy", version)
    else:
        succeeds(update(version), f"to {version}", version)


# ---- what it starts from ----


def build(program, version, source=REPO):
    run_long("docker", "buildx", "build", "--load", "--target", program, "--build-arg", f"VERSION={version}",
             "--tag", f"{IMAGE}{program}:{version}", str(source))


def run_long(*args):
    r = subprocess.run(args, env=guide.ENV, capture_output=True, text=True, timeout=900)
    assert r.returncode == 0, f"{' '.join(args)}\n{r.stdout}{r.stderr}"


def release_folder(name, source=REPO, compose_yaml=None, store_format=None):
    folder = HOME / "releases" / name
    (folder / "deploy").mkdir(parents=True)
    for file in "compose.yaml", "store-format", "update.sh":
        shutil.copy(source / "deploy" / file, folder / "deploy" / file)
    if compose_yaml:
        (folder / "deploy/compose.yaml").write_text(compose_yaml)
    if store_format:
        (folder / "deploy/store-format").write_text(store_format)
    return folder


def newer_source():
    """This commit's source outside the repository, with a newer format of the store."""
    source = HOME / "newer-source"
    shutil.copytree(REPO, source, ignore=shutil.ignore_patterns(".git", ".runs", "node_modules", "__pycache__"))
    store = source / "internal/store/store.go"
    now = int((source / "deploy/store-format").read_text())
    text, found = re.subn(rf"^const schemaVersion = {now}$", f"const schemaVersion = {now + 1}", store.read_text(), flags=re.M)
    check(found == 1, "the source has one line with the store's format")
    store.write_text(text)
    (source / "deploy/store-format").write_text(f"{now + 1}\n")
    return source


def versions():
    print(f"\n=== The versions: the last release is {LAST}")
    source = newer_source()
    for program in "hub", "agent":
        build(program, HERE)
        build(program, NEWER, source)
    # Each of these has one thing wrong.
    build("agent", HUB_WRONG)
    run("docker", "tag", f"{IMAGE}hub:{HERE}", f"{IMAGE}hub:{HUB_WRONG}")
    build("hub", AGENT_WRONG)
    run("docker", "tag", f"{IMAGE}agent:{HERE}", f"{IMAGE}agent:{AGENT_WRONG}")
    for program in "hub", "agent":  # the hub's program as the agent: it does not know the agent's flags
        run("docker", "tag", f"{IMAGE}hub:{HERE}", f"{IMAGE}{program}:{AGENT_DIES}")

    for version in HERE, HUB_WRONG, AGENT_WRONG, AGENT_DIES, NO_IMAGES:
        serve[version] = str(release_folder(version))
    serve[NEWER] = str(release_folder(NEWER, source))
    serve[NEW_COMPOSE] = str(release_folder(NEW_COMPOSE, compose_yaml=here_compose + "# new in this release\n"))
    link = re.findall(r"logs-aggregator/([^/]+)/deploy/update\.sh", guide.STEPS["update-fetch"])
    check(len(link) == 1, "the guide downloads the script of one version", str(link))
    serve[link[0]] = str(REPO)


def install_last():
    print(f"\n=== Install {LAST}, as released")
    script = HOME / "setup-last.sh"
    text, found = re.subn(r"^VERSION=\S+$", f"VERSION={LAST}", (REPO / "deploy/setup.sh").read_text(), flags=re.M)
    check(found == 1, "setup.sh has one line with its version")
    script.write_text(text)
    # setup.sh downloads this version's own files.
    setup.control(version=LAST, serve={}, download=[LAST], built=[])
    code, out = guide.in_terminal(["sh", str(script), str(FOLDER)], setup.keys(), env=ENV, what="setup.sh")
    check(code == 0 and "Reach the page from outside" in out, "it installs", out)
    for program in "hub", "agent":
        digests = run("docker", "image", "inspect", "--format", "{{json .RepoDigests}}", f"{IMAGE}{program}:{LAST}")
        check(f"{IMAGE}{program}@sha256:" in digests, f"the {program} of {LAST} was downloaded from the registry", digests)
        print(f"      {digests.strip()}")
    env = FOLDER / ".env"
    text, found = re.subn(r"^LOGS_AGGREGATOR_MAX_SIZE=.*$", "LOGS_AGGREGATOR_MAX_SIZE=6GiB", env.read_text(), flags=re.M)
    env.write_text(text if found else f"{text.rstrip()}\nLOGS_AGGREGATOR_MAX_SIZE=6GiB\n")
    compose("up", "-d")
    guide.wait_hub()
    setup.remember_secrets(FOLDER)
    guide.start_app()
    say()
    shutil.copy(SCRIPT, FOLDER / "update.sh")


# ---- the checks ----


def refusals():
    print("\n=== Refusals")
    before = snapshot()
    for args in (), ("v1.2.3", "a", "b"), ("0.1.1",), ("latest",), ("v1.2",), ("v1.2.3;x",), ("v1.2.3\nv1.2.3",), ("v1..3",), (HERE, ""):
        fails(update(*args), "usage:", f"it refuses {args}")
        check(calls() == [], "before it does anything", str(calls()))
    empty = HOME / "empty"
    empty.mkdir()
    fails(update(HERE, cwd=empty), "not the folder of an install", "it refuses a folder that is not an install")
    check(list(empty.iterdir()) == [], "and writes nothing there")
    for what, version, says in (
        ("a version that does not exist", NO_SUCH, "Is there such a version"),
        ("a version whose files exist but whose images don't", NO_IMAGES, "could not be downloaded"),
    ):
        out = fails(update(version), says, f"it refuses {what}")
        check("Nothing was changed" in out and f"logs-aggregator {LAST} runs." in out, "and says so", out)
        unchanged(before)
    fails(update(HERE, fail=("docker", "^compose pull$")), "could not be downloaded", "a failed pull stops it")
    unchanged(before)


def guide_step(name, was, version):
    """A step of the guide, with the test's version in place of the guide's."""
    commands = guide.STEPS[name]
    if was:
        commands, found = re.subn(rf"(update\.sh ){re.escape(was)}\b", rf"\g<1>{version}", commands)
        check(found == 1, f"step {name} names {was}", commands)
    print(f"\n--- {name}\n{commands}", end="", flush=True)
    r = subprocess.run(["bash", "-ec", commands], cwd=FOLDER, env=ENV, stdin=subprocess.DEVNULL, text=True,
                       stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=600)
    guide.printed.append(r.stdout)
    check(r.returncode == 0, f"step {name}", r.stdout)
    return r.stdout


def guide_version(name):
    return re.search(r"update\.sh (v\d+\.\d+\.\d+)", guide.STEPS[name])[1]


def from_last_release():
    global LAST_FORMAT
    print("\n=== Update from the last release")
    said = subprocess.run(["curl", "-fsL", f"https://raw.githubusercontent.com/samred-adebayo/logs-aggregator/{LAST}/deploy/store-format"],
                          capture_output=True, text=True).stdout
    LAST_FORMAT = int(said or 2)
    differ = int((REPO / "deploy/store-format").read_text()) > LAST_FORMAT
    env = (FOLDER / ".env").read_text()
    login, key = setup.hash_line(FOLDER), setup.agent_key()
    (FOLDER / "update.sh").unlink()

    rules(mark=True)
    guide_step("update-fetch", None, None)
    check((FOLDER / "update.sh").read_bytes() == SCRIPT.read_bytes(), "the download is this commit's script")
    out = guide_step("update-command", guide_version("update-command"), HERE)
    check(f"logs-aggregator {HERE} runs" in out, "it updates", out)
    runs(HERE)
    check(env_version() == HERE and (FOLDER / ".env").read_text() == env.replace(LAST, HERE), ".env differs in the version only")
    check((FOLDER / ".env.old").read_text() == env, "and the old one is in .env.old")
    check(setup.hash_line(FOLDER) == login and setup.agent_key() == key, "the password and the agent's key stay")
    all_lines_there()
    check(COPY.exists() == differ, "a copy is made only when the format is newer", str(differ))
    if not differ:
        check(not called_sudo() and ("docker", "compose stop") not in calls(), "nothing is stopped for a copy, and sudo is not called", str(calls()))
    say()

    back = guide_version("back-command")
    rules()
    out = guide_step("back-copy-command" if differ else "back-command", back, LAST)
    check(f"logs-aggregator {LAST} runs" in out, "and goes back", out)
    runs(LAST)
    all_lines_there()
    succeeds(update(HERE, env={**ENV, "LOGS_AGGREGATOR_VERSION": "v9.9.9", "COMPOSE_FILE": "/nowhere.yaml"}),
             "with other variables in the shell it updates just the same", HERE)
    check("-max-size=6GiB" in inspect(HUB)["Config"]["Cmd"], "the hub has the limit of .env")
    all_lines_there()


def called_sudo():
    return [line for tool, line in calls() if tool == "sudo"]


def sudo_as_said(out, what):
    said, first = out.find("sudo is used"), out.find("[sudo is called]")
    check(0 <= said < first, f"{what}: it says what sudo is for before the first call", out)
    odd = [line for line in called_sudo() if not any(re.search(use, line) for use in SUDO_USES)]
    check(odd == [], "and uses it for the copy only", str(odd))


def without_sudo():
    print("\n=== sudo")
    out = succeeds(update(HERE, mark=True), "the version that runs: it checks and starts", HERE)
    check(not called_sudo() and not COPY.exists(), "no sudo and no copy", str(calls()))
    setup.make_path(without={"sudo"})
    own_tools()
    succeeds(update(HERE), "also on a server without sudo", HERE)
    if os.geteuid() != 0:
        out = fails(update(NEWER), "sudo is not installed", "a copy needs it")
        check("Nothing was changed" in out, "and nothing is changed", out)
    setup.make_path()
    own_tools()


def own_tools():
    for name, text in ("mv", MV), ("df", DF), ("date", DATE):
        (BIN / name).write_text(text)
        (BIN / name).chmod(0o755)


def disk_space():
    print("\n=== Disk space")
    du = ("sudo", r"^du -sk ", "1000\t/volume\n", 0)
    before = snapshot()
    marker("df-free", "1099")
    out = fails(update(NEWER, answers=[du]), "does not fit", "free space just under what is needed is refused")
    check(all(number in out for number in ("1000 KiB", "1100 KiB", "1099 KiB")), "it shows the numbers", out)
    check(("docker", "compose stop") not in calls() and f"logs-aggregator {HERE} runs." in out, "before anything stops", out)
    unchanged(before)
    marker("df-free", "1100")
    out = succeeds(update(NEWER, answers=[du]), "just enough is enough", NEWER)
    check("1000 KiB, and 1100 KiB are free" in out, "with both numbers", out)
    marker("df-free")
    to(HERE)
    out = succeeds(update(NEWER, answers=[("sudo", r"^du -sk ", "", 1)]), "when the size can't be read it goes on", NEWER)
    check("free space was not checked" in out, "and says so", out)
    to(HERE)
    if LINUX:
        out = succeeds(update(NEWER), "with the real numbers", NEWER)
        check(re.search(r"The store takes \d+ KiB", out), "the size is read", out)
        to(HERE)


def newer_format():
    print("\n=== A newer store format")
    # A copy from before would pass for the one that this update has to make.
    subprocess.run([*SUDO, "rm", "-rf", str(COPY)], check=True)
    say()
    old = ids()
    marker("kill-after-env", "")
    code, out = update(NEWER, mark=True)
    check(code != 0 and env_version() == NEWER, "killed right after .env changed", out)
    check(COPY.exists() and header(COPY) == 2 and wal_size(COPY) == 0, "the copy was made before that")
    check(ids() == old and inspect(HUB)["Config"]["Image"].endswith(HERE), "and the containers are the old ones")
    env_old = (FOLDER / ".env.old").read_text()
    out = succeeds(update(NEWER, mark=True), "the same command takes it for an update from the old version", NEWER)
    check(f"copied to {FOLDER.resolve()}/store-copy" in out, "it shows the copy's full path", out)
    check("treat it as a secret" in out and "sudo rm -r store-copy" in out, "and how to delete it", out)
    check((FOLDER / ".env.old").read_text() == env_old, ".env.old keeps the old version")
    sudo_as_said(out, "with a copy")
    check(header(COPY) == 2, "the copy has format 2")
    check(opened(volume_to("now"), "PRAGMA user_version") == [(3,)], "while the store has 3")
    all_lines_there()


def going_back():
    print("\n=== Going back")
    before = snapshot()
    out = fails(update(HERE), "older store format", "without a copy it is refused")
    check(f"sh update.sh {HERE} store-copy" in out and "Nothing was changed" in out, "and says why and how", out)
    unchanged(before)

    bad = HOME / "bad"
    for name in "newer", "no-db", "no-pem", "empty-wal":
        run(*SUDO, "mkdir", "-p", str(bad))
        run(*SUDO, "cp", "-a", str(COPY), str(bad / name))
    run(*SUDO, "rm", str(bad / "no-db/logs.db"))
    run(*SUDO, "rm", str(bad / "no-pem/hub.pem"))
    subprocess.run([*SUDO, "dd", f"of={bad / 'newer/logs.db'}", "bs=1", "seek=63", "conv=notrunc"], input=b"\x03",
                   check=True, capture_output=True)
    run(*SUDO, "touch", str(bad / "empty-wal/logs.db-wal"))
    for copy, says in (
        ("newer", "has format 3"), ("missing", "no logs.db"), ("no-db", "no logs.db"), ("no-pem", "no hub.pem"),
    ):
        fails(update(HERE, str(bad / copy), mark=True), says, f"a copy that is {copy} is refused")
        unchanged(before)
    rules(mark=True)
    out = guide_step("back-copy-command", guide_version("back-copy-command"), HERE)
    check(f"logs-aggregator {HERE} runs" in out, "with the right copy it goes back", out)
    sudo_as_said(out, "going back")
    runs(HERE)
    check(not (FOLDER / "store-copy.restoring").exists(), "no marker is left")
    all_lines_there()
    out = succeeds(update(HERE, str(bad / "empty-wal")), "a copy with an empty logs.db-wal counts, also when the formats are equal", HERE)
    check("in place of the store" in out, "and is put in place", out)
    fails(update(NEWER, "store-copy"), "newer store format", "an update takes no copy")


def killed_hub():
    print("\n=== A killed hub")
    say()
    run("docker", "kill", HUB)
    check(wal_size(volume_to("killed")) > 0, "a killed hub leaves logs.db-wal")
    out = succeeds(update(NEWER, mark=True), "the update works all the same", NEWER)
    check("was not stopped cleanly" in out, "the hub is started and stopped once first", out)
    check(wal_size(COPY) == 0 and header(COPY) == 2, "the copy has no logs.db-wal with content")
    check(all(line in texts_in(COPY) for line in lines), "and has every line from before the kill")
    to(HERE)
    all_lines_there()

    # The newer hub, killed right after it upgraded the store.
    compose("stop")
    compose("up", "-d", "hub", version=NEWER)
    guide.wait_hub()
    run("docker", "kill", HUB)
    trap = volume_to("trap")
    check(header(trap) == 2 and opened(trap, "PRAGMA user_version") == [(3,)], "logs.db says 2 while the store is at 3")
    byhand = HOME / "byhand"
    run(*SUDO, "docker", "compose", "-p", PROJECT, "cp", "-a", "hub:/data", str(byhand), cwd=FOLDER)
    before, store = snapshot(), volume_files()
    out = fails(update(HERE, str(byhand)), "logs.db-wal with content", "a copy of it is refused for the older version")
    check("Nothing was done" in out and "copy-the-store" in out, "with the way by hand", out)
    unchanged(before)
    check(volume_files() == store, "and the volume is as it was")

    # From the same state, the older version's container made by hand.
    compose("create", "hub", version=HERE)
    check(env_version() == HERE, ".env has the older version")
    copy = files_in(COPY)
    out = succeeds(update(NEWER), "an update from there works", NEWER)
    check("No new copy is made" in out and "stays" in out, "the new copy is not taken for one of format 2", out)
    check(files_in(COPY) == copy and not (FOLDER / "store-copy.new").exists(), "and the older store-copy stays")
    to(HERE)

    print("\n--- a logs.db-wal that never goes away")
    run("docker", "kill", HUB)
    root = f"{setup.REAL['sudo']} " if SUDO else ""
    add_wal = f"{root}sh -c 'echo left >\"$1/logs.db-wal\"' sh '{FOLDER}/store-copy.new'"
    copy = files_in(COPY)
    out = fails(update(NEWER, then=("sudo", r" cp -a hub:/data ", add_wal)), "still has a logs.db-wal", "it is refused")
    check(f"logs-aggregator {HERE} runs." in out, "and the old containers run", out)
    runs(HERE)
    check(files_in(COPY) == copy and not (FOLDER / "store-copy.new").exists(), "the older copy stays, and no half one")


def failed_copy():
    print("\n=== A copy that fails")
    copy, env = files_in(COPY), (FOLDER / ".env").read_bytes()
    out = fails(update(NEWER, fail=("sudo", r" cp -a hub:/data ")), "could not be copied", "a disk that fills up, for one")
    check("Nothing was changed" in out and f"logs-aggregator {HERE} runs." in out, "the old version runs again", out)
    check(files_in(COPY) == copy and (FOLDER / ".env").read_bytes() == env, "the older copy and .env stay")
    runs(HERE)

    disconnect()
    out = fails(update(NEWER, fail=("sudo", r" cp -a hub:/data ")), "could not be copied", "with containers that have no network")
    check(f"logs-aggregator {HERE} runs." in out, "they are made anew", out)
    runs(HERE)


def taken_port():
    print("\n=== A taken port")

    def stopped():
        compose("stop")
        return TakenPort()

    with stopped():
        out = fails(update(HERE), "could not be started", "a start of the version that runs fails")
    disconnect()
    succeeds(update(HERE), "with the port free, the same command succeeds", HERE)

    with stopped():
        out = fails(update(NEWER), "could not be started", "an update fails")
        check(f"sh update.sh {HERE} store-copy" in out, "and prints the way back", out)
    disconnect()
    succeeds(update(NEWER), "with the port free, the same command succeeds", NEWER)

    with stopped():
        fails(update(HERE, "store-copy"), "could not be started", "a way back fails")
    disconnect()
    succeeds(update(HERE, "store-copy"), "with the port free, the same command succeeds", HERE)

    with stopped():
        out = fails(update(NEWER, fail=("sudo", r" cp -a hub:/data ")), "could not be copied", "a copy fails, and the restart too")
        check("could not be started" in out and f"sh update.sh {HERE}" in out, "it says so and shows the command", out)
    disconnect()
    succeeds(update(NEWER), "with the port free, the same command succeeds", NEWER)
    to(HERE)
    all_lines_there()


def compose_yaml():
    print("\n=== compose.yaml")
    file = FOLDER / "compose.yaml"
    kept = file.read_text()
    mine = here_compose + "# mine\n"
    released = here_compose + "# new in this release\n"
    only_you, new, both = "Only you changed it", "has a new compose.yaml", "by the release .* and by you"
    for what, content, version, says in (
        ("all three the same", here_compose, HERE, None),
        ("only yours differs", mine, HERE, only_you),
        ("yours is the new one", released, NEW_COMPOSE, None),
        ("only the release's differs", here_compose, NEW_COMPOSE, new),
        ("both differ", mine, NEW_COMPOSE, both),
    ):
        file.write_text(content)
        code, out = update(version, fail=("docker", "^compose pull$"))
        found = [text for text in (only_you, new, both) if re.search(text, out)]
        check(code != 0 and found == ([says] if says else []), f"{what}: {says or 'nothing is said'}", out)
        check(file.read_text() == content, "and the file stays as it was")
        if says == new:
            check(f"/{NEW_COMPOSE}/deploy/compose.yaml" in out, "with the command that fetches the new one", out)
        check(not list(FOLDER.glob("compose.yaml.*")), "no download is left")
    file.write_text(kept)


def failed_checks():
    print("\n=== Failed checks")

    def check_and_go_back(version, says, what):
        out = fails(update(version), says, what)
        check(printed_command(out) == [HERE], "it prints the command that goes back", out)
        out = fails(update(version), says, "a repeated run fails the same way")
        check(printed_command(out) == [HERE], "and takes the way back from .env.old", out)
        succeeds(update(*printed_command(out)), "that command works", HERE)

    check_and_go_back(HUB_WRONG, "hub does not say", "a hub that says another version")
    check_and_go_back(AGENT_WRONG, "agent does not say", "an agent that says another version")
    check_and_go_back(AGENT_DIES, "agent keeps restarting", "a program that keeps restarting")

    file = FOLDER / "compose.yaml"
    kept = file.read_text()
    file.write_text(kept.replace("127.0.0.1:7071:7071", "127.0.0.1:7999:7071"))
    marker("fast-date", "0")
    out = fails(update(NEWER), "page did not answer", "a page that does not answer")
    marker("fast-date")
    check(printed_command(out) == [HERE, "store-copy"], "with a copy, the command includes it", out)
    check("copy come back only as far as Docker" in out and "copy-the-store" in out, "it says what the restore does", out)
    file.write_text(kept)
    succeeds(update(*printed_command(out)), "that command works", HERE)
    all_lines_there()


def stopped_part_way():
    print("\n=== Stopped part-way")

    def finishes(args, what, version):
        succeeds(update(*args), f"{what}: the same command finishes", version)
        all_lines_there()

    for what, rule in (
        ("the removal of a half copy", ("sudo", r"^rm -rf .*/store-copy\.new$")),
        ("the stop", ("docker", r"^compose stop$")),
        ("the second removal of a half copy", ("sudo", r"^rm -rf .*/store-copy\.new$", 2)),
        ("the copy", ("sudo", r" cp -a hub:/data ")),
        ("the removal of the old copy", ("sudo", r"^rm -rf .*/store-copy$")),
        ("the copy's new name", ("sudo", r"^mv ")),
        ("the start", ("docker", r"^compose up -d$")),
    ):
        say()
        code, out = update(NEWER, kill=rule)
        check(code == -signal.SIGKILL, f"killed after {what}", out)
        finishes((NEWER,), what, NEWER)
        check(header(COPY) == 2 and lines[-1] in texts_in(COPY), "the copy is of the old store, with its newest line")
        to(HERE)

    marker("kill-after-env", "")
    code, out = update(NEWER)
    check(code != 0 and env_version() == NEWER, "killed after .env changed", out)
    finishes((NEWER,), "after .env", NEWER)
    to(HERE)

    run("docker", "rm", "-f", HUB)
    code, out = update(NEWER, kill=("docker", r"^compose create hub$"))
    check(code == -signal.SIGKILL, "without a hub container, killed after it is made", out)
    finishes((NEWER,), "the hub's container", NEWER)

    print("\n--- while the copy is put back")
    for what, rule in (
        ("the stop", ("docker", r"^compose stop$")),
        ("the first create", ("docker", r"^compose create$")),
        ("the removal of the hub", ("docker", r"^compose rm -f hub$")),
        ("the removal of the volume", ("docker", r"^volume rm ")),
        ("the second create", ("docker", r"^compose create$", 2)),
        ("the copy into the volume", ("sudo", r" cp -a .*/\. hub:/data$")),
        ("the start", ("docker", r"^compose up -d$")),
        (".env", None),
    ):
        if env_version() == HERE:
            succeeds(update(NEWER), "to the newer version again", NEWER)
        if rule:
            code, out = update(HERE, "store-copy", kill=rule)
            check(code == -signal.SIGKILL, f"killed after {what}", out)
        else:
            marker("kill-after-env", "")
            code, out = update(HERE, "store-copy")
            check(code != 0 and env_version() == HERE, f"killed after {what}", out)
        if (FOLDER / "store-copy.restoring").exists():
            before = snapshot()
            out = fails(update(HERE), "restore of the store did not finish", "without the copy it is refused")
            check(f"sh update.sh {HERE} store-copy" in out, "and shows the command", out)
            unchanged(before)
        finishes((HERE, "store-copy"), what, HERE)

    print("\n--- while the copy command is still running")
    for how in signal.SIGINT, signal.SIGKILL:
        say()
        env, waiting = (FOLDER / ".env").read_bytes(), HOME / "waiting"
        waiting.unlink(missing_ok=True)
        rules(hang=("sudo", r" cp -a hub:/data ", str(waiting)))
        process = subprocess.Popen(
            ["sh", "update.sh", NEWER], cwd=FOLDER, env=ENV, stdin=subprocess.DEVNULL, text=True,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, start_new_session=True,
            # A test that runs in the background would pass Ctrl-C on as ignored.
            preexec_fn=lambda: signal.signal(signal.SIGINT, signal.SIG_DFL),
        )
        wait_for("the copy command runs", waiting.exists, 120)
        os.killpg(process.pid, how)
        out = process.communicate(timeout=300)[0]
        guide.printed.append(out)
        check(process.returncode != 0 and (FOLDER / ".env").read_bytes() == env, f"stopped with {how.name}", out)
        if how == signal.SIGINT:
            check(f"logs-aggregator {HERE} runs." in out, "after Ctrl-C the old containers run again", out)
            runs(HERE)
        finishes((NEWER,), how.name, NEWER)
        to(HERE)


def no_secret_shows():
    print("\n=== Secrets")
    setup.remember_secrets(FOLDER)
    tokens = setup.TOKENS.read_text().split()
    setup.secrets.update({f"token {i}": token.split(".")[1] for i, token in enumerate(tokens)})
    check(tokens != [], "a token was made")
    places = {"what the script and the commands showed": "".join(guide.printed)}
    for name in HUB, AGENT:
        places[f"the log of {name}"] = guide.logs(name)
    for where, text in places.items():
        leaked = [what for what, secret in setup.secrets.items() if secret in text]
        check(not leaked, f"no token, password, hash or agent key in {where}", str(leaked))


def clean_up():
    run("docker", "rm", "-f", APP, ok=False)
    setup.remove_install(HOME)


def main():
    assert not setup.project_things(), f"there are containers or volumes of {PROJECT} already; this test would delete them"
    check(SCRIPT.exists(), "there is a script, deploy/update.sh")
    try:
        setup.make_path()
        own_tools()
        versions()
        install_last()
        refusals()
        from_last_release()
        without_sudo()
        disk_space()
        newer_format()
        going_back()
        killed_hub()
        failed_copy()
        taken_port()
        compose_yaml()
        failed_checks()
        stopped_part_way()
        no_secret_shows()
    finally:
        clean_up()
    print("\nEverything the update script promises holds.")


if __name__ == "__main__":
    main()
