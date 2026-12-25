#!/usr/bin/env python3
"""Follows docs/DEPLOY.md on a machine with Docker, and checks what it promises.

It runs the guide's own commands, read from the guide. Each ```bash block there has a
name, in a comment such as <!-- step: fetch -->, or a comment that says why it is "not in
CI". A block with neither, or a step that no test runs, is a failure, so the guide and its
tests can't drift apart. The steps of the setup script, in SETUP_STEPS, are run by
test_setup.py, those of the update script, in UPDATE_STEPS, by test_update.py, and the
rest by this script.

Images with the tags v0.1.0 and v0.1.1 must have been built before. They stand in for the
published ones. The differences from what a person types are in `stand_in` below.

    python3 deploy/test_guide.py

On a machine that is not a throw-away one, set TEST_PREFIX, such as TEST_PREFIX=lagg-test-.
Everything it makes in Docker then has a name that starts with it, and is removed at the
end. It asks the hub only about its own three containers, but the agent does read the logs
of every container on the machine into the store, which is deleted too.
"""

import http.client
import json
import os
import pty
import re
import select
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
from collections import Counter
from http.cookies import SimpleCookie
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent
GUIDE = (REPO / "docs/DEPLOY.md").read_text()
PREFIX = os.environ.get("TEST_PREFIX", "")
PROJECT = PREFIX + "logs-aggregator"
HUB, AGENT, APP = f"{PROJECT}-hub-1", f"{PROJECT}-agent-1", f"{PREFIX or 'test-'}app"
IMAGE = "ghcr.io/samred-adebayo/logs-aggregator-"
# The image the programs are built with. It has a shell, which theirs have not.
GO_IMAGE = re.search(r"(golang:\S+)", (REPO / "Dockerfile").read_text())[1]
LINUX = sys.platform == "linux"
SUDO = ["sudo"] if LINUX and os.geteuid() != 0 else []

# Made up for this test.
PASSWORD = "Madeup4TheGuideTest"
PASSWORD_2 = "Madeup4TheGuideTest-2"

SETUP_STEPS = {"setup-fetch", "setup"}  # test_setup.py runs these
UPDATE_STEPS = {"update-fetch", "update-command", "back-command", "back-copy-command"}  # test_update.py

HOME = Path(tempfile.mkdtemp(prefix="guide-"))
FOLDER = HOME / "logs-aggregator"
ENV = {**os.environ, "HOME": str(HOME)}
# With another HOME the Docker command would lose its settings and plugins.
ENV.setdefault("DOCKER_CONFIG", str(Path.home() / ".docker"))
if PREFIX:
    ENV["COMPOSE_PROJECT_NAME"] = PROJECT

printed = []  # what every command wrote, to look for secrets in
ran = set()


def check(ok, what, more=""):
    if not ok:
        raise AssertionError(f"{what}\n{more}")
    print(f"  ok  {what}", flush=True)


def wait_for(what, ask, seconds=60):
    end = time.monotonic() + seconds
    while True:
        if answer := ask():
            return answer
        if time.monotonic() > end:
            raise AssertionError(f"not within {seconds} s: {what}")
        time.sleep(0.2)


# ---- the guide's commands ----


def read_steps():
    steps = {}
    blocks = re.findall(r"(?:^ *<!-- (.*?) -->\n)?^ *```bash\n(.*?)^ *```", GUIDE, re.S | re.M)
    for note, commands in blocks:
        kind, _, name = note.partition(": ")
        if kind == "step":
            assert name not in steps, f"two steps are named {name}"
            steps[name] = commands
        else:
            assert kind == "not in CI", f"a block of the guide has no name:\n{commands}"
    assert len(blocks) == GUIDE.count("```bash"), "a bash block could not be read"
    return steps


STEPS = read_steps()


def stand_in(commands):
    """The only ways in which the commands differ from the guide's."""
    # The files of this commit, and not those of a published version.
    commands = re.sub(
        r"https://raw\.githubusercontent\.com/samred-adebayo/logs-aggregator/v[\d.]+/",
        f"file://{REPO}/",
        commands,
    )
    # These images were built here, and nothing is published yet.
    commands = re.sub(r"docker compose pull( &&)?\n", "", commands)
    if PREFIX:
        commands = commands.replace("logs-aggregator-hub-1", HUB)
        # A volume's name too, or a test beside a real install would name that one's store.
        commands = commands.replace("logs-aggregator_", f"{PROJECT}_")
    if not LINUX:  # Docker Desktop hides who owns a file, and there may be no sudo.
        commands = commands.replace("sudo install -d -m 700 -o 65532 -g 65532", "mkdir -m 700")
    if not SUDO:
        commands = commands.replace("sudo ", "")
    return commands


def command_of(step):
    """The step's shell command, stopping at the first line that fails."""
    ran.add(step)
    commands = stand_in(STEPS[step])
    print(f"\n--- {step}\n{commands}", end="", flush=True)
    return ["bash", "-ec", commands]


def step(name, ok=True):
    """Runs a step, which must succeed, or with ok=False must fail."""
    r = subprocess.run(
        command_of(name),
        cwd=FOLDER if FOLDER.exists() else HOME,
        env=ENV, stdin=subprocess.DEVNULL, text=True,
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=180,
    )
    printed.append(r.stdout)
    check((r.returncode == 0) == ok, f"step {name}" + ("" if ok else " fails"), r.stdout)
    return r.stdout


def in_terminal(command, keys=(), cwd=None, env=ENV, what="the command"):
    """Runs a command in a terminal of its own. keys are (wait for this text, how often, type that)."""
    pid, terminal = pty.fork()
    if pid == 0:
        os.chdir(cwd or HOME)
        os.execvpe(command[0], command, env)
    out, keys, end = b"", list(keys), time.monotonic() + 180
    while True:
        while keys and out.count(keys[0][0]) >= keys[0][1]:
            os.write(terminal, keys.pop(0)[2])
        if not select.select([terminal], [], [], max(0, end - time.monotonic()))[0]:
            os.kill(pid, signal.SIGKILL)
            raise AssertionError(f"{what} hangs:\n{out.decode(errors='replace')}")
        try:
            got = os.read(terminal, 4096)
        except OSError:  # how Linux says that the other side is closed
            got = b""
        if not got:
            break
        out += got
    code = os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1])
    os.close(terminal)
    printed.append(out.decode(errors="replace"))
    return code, printed[-1]


def typed(name, *keys):
    """Runs a step in a terminal of its own. keys are pairs: wait for this text, type that."""
    return in_terminal(command_of(name), keys, cwd=FOLDER, what=f"step {name}")


def set_password(name, password):
    line = password.encode() + b"\r"
    code, out = typed(name, (b"characters):", 1, line), (b"again:", 1, line))
    check(code == 0 and "saved a hash" in out, f"step {name}", out)


# ---- looking at the result ----


def run(*args, ok=True, cwd=None):
    r = subprocess.run(args, env=ENV, cwd=cwd, text=True, capture_output=True, timeout=180)
    if ok and r.returncode != 0:
        raise AssertionError(f"{' '.join(args)}\n{r.stdout}{r.stderr}")
    return r.stdout + r.stderr


def inspect(name):
    return json.loads(run("docker", "inspect", name))[0]


def logs(name):
    return run("docker", "logs", name)


def say(text, stream=1):
    """Makes the test's own app print a line."""
    run("docker", "exec", APP, "sh", "-c", f'echo "$1" > /proc/1/fd/{stream}', "sh", text)


class Browser:
    """The page's requests, with the cookie it would keep."""

    def __init__(self):
        self.cookie = ""

    def ask(self, method, path, body=None, host="127.0.0.1:7071", origin=None):
        c = http.client.HTTPConnection("127.0.0.1", 7071, timeout=20)
        headers = {"Host": host, "Content-Type": "application/json", "Cookie": self.cookie}
        if origin:
            headers["Origin"] = origin
        c.request(method, path, body and json.dumps(body), headers)
        r = c.getresponse()
        for value in SimpleCookie(r.getheader("Set-Cookie", "")).values():
            self.cookie = f"{value.key}={value.value}"
        return r, c

    def status(self, *args, **more):
        r, c = self.ask(*args, **more)
        c.close()
        return r.status

    def log_in(self, password, want=200):
        got = self.status("POST", "/api/login", {"password": password})
        check(got == want, f"logging in gives {want}", str(got))

    def lines(self, container):
        """Every stored line of one of the test's own containers."""
        assert container in (HUB, AGENT, APP)
        lines, cursor = [], ""
        while cursor is not None:
            r, c = self.ask("GET", f"/api/lines?container={container}&limit=1000" + (cursor and f"&cursor={cursor}"))
            assert r.status == 200, r.status
            body = json.load(r)
            c.close()
            lines += body["lines"]
            cursor = body["next"]
        return lines

    def texts(self):
        return [line["text"] for line in self.lines(APP)]


def wait_hub():
    def answers():
        try:
            return Browser().status("GET", "/api/session") == 200
        except OSError:
            return False

    wait_for("the hub answers", answers)


def each_once(browser, want):
    wait_for(f"the store has {len(want)} lines of the app", lambda: len(browser.texts()) >= len(want))
    count = Counter(browser.texts())
    check(count == Counter(want), f"the app's {len(want)} lines are stored, each once", str(count))


def port_answers(address, port):
    try:
        socket.create_connection((address, port), timeout=3).close()
        return True
    except OSError:
        return False


def own_address():
    """This machine's address on the network, as another machine would use it."""
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
        s.connect(("192.0.2.1", 9))  # sends nothing
        return s.getsockname()[0]


# ---- the checks ----


def images_hold_no_secret():
    print("\n=== What is in the images")
    base = re.search(r"^FROM (gcr\.io/distroless/\S+)", (REPO / "Dockerfile").read_text(), re.M)[1]
    run("docker", "pull", "-q", base)

    def files(image, *command):
        name = f"{PREFIX or 'test-'}files"
        run("docker", "create", "--name", name, image, *command)
        try:
            tar = subprocess.Popen(["docker", "export", name], stdout=subprocess.PIPE, env=ENV)
            listing = subprocess.run(["tar", "tf", "-"], stdin=tar.stdout, text=True, capture_output=True, check=True)
            return set(listing.stdout.split())
        finally:
            run("docker", "rm", name)

    of_base = files(base, "none")
    for program, user in ("hub", "65532:65532"), ("agent", "0"):
        image = f"{IMAGE}{program}:v0.1.0"
        added = files(image) - of_base - {"usr/local/", "usr/local/bin/"}
        check(added == {"data/", f"usr/local/bin/{program}"}, f"{program}: only the program and an empty folder", str(added))
        history = run("docker", "history", "--no-trunc", "--format", "{{.CreatedBy}}", image)
        check(not re.search(r"lagg1\.|pbkdf2|PRIVATE KEY|password|secret", history, re.I), f"{program}: nothing secret in its history", history)
        config = json.loads(run("docker", "image", "inspect", image))[0]["Config"]
        check(config["User"] == user, f"{program}: runs as {user}", config["User"])
        check([e for e in config["Env"] if not re.match("PATH=|SSL_CERT_FILE=", e)] == [], f"{program}: sets no variable", str(config["Env"]))
        for tag in "v0.1.0", "v0.1.1":
            got = run("docker", "run", "--rm", "--name", f"{PREFIX or 'test-'}version", f"{IMAGE}{program}:{tag}", "-version")
            check(got == f"logs-aggregator {tag}\n", f"{program} -version prints {tag}", got)


def start_app():
    """An app whose lines the test can choose: the Go image has a shell, and is here for the build."""
    run("docker", "run", "-d", "--name", APP, GO_IMAGE, "sleep", "infinity")


def secret_files():
    inside = run(*SUDO, "ls", "-ln", str(FOLDER / "secrets/hub"))
    return [line.split() for line in inside.splitlines() if not line.startswith("total")]


def install():
    print("\n=== Install")
    step("versions")
    step("fetch")
    step("version")
    # A setting of one's own, which fetching the files again must keep.
    env = FOLDER / ".env"
    setting = "LOGS_AGGREGATOR_MAX_SIZE=6GiB"
    text, found = re.subn(r"^LOGS_AGGREGATOR_MAX_SIZE=.*$", setting, env.read_text(), flags=re.M)
    env.write_text(text if found else f"{text.rstrip()}\n{setting}\n")
    mine = env.read_text()
    step("fetch")
    check(env.read_text() == mine, "fetching the files again keeps the changed .env")
    step("folders")
    step("pull")
    # Ctrl-C at each place where someone may press it.
    code, out = typed("password", (b"characters):", 1, b"\x03"))
    check(code != 0 and secret_files() == [], "Ctrl-C at the first question saves nothing", out)
    line = PASSWORD.encode() + b"\r"
    code, out = typed("password", (b"characters):", 1, line), (b"again:", 1, line + b"\x03"))
    if code != 0:  # it can also be done before the key arrives
        check(secret_files() == [], "Ctrl-C while it saves leaves no file", out)
    set_password("password", PASSWORD)
    (file,) = secret_files()
    check(file[0].startswith("-rw-------"), "only its owner can read the password file", str(file))
    if LINUX:
        check(file[2:4] == ["65532", "65532"], "the hub's user owns it", str(file))

    start_app()
    say("old 1")
    # Something else listens on the hub's port.
    with socket.socket() as taken:
        taken.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        taken.bind(("127.0.0.1", 7071))
        taken.listen()
        step("hub", ok=False)
    step("hub-port-taken")
    wait_hub()
    step("hub")
    wait_hub()
    check("hub: login is on" in logs(HUB), "the hub says that the login is on")


def agent_enrolls():
    print("\n=== The agent")
    step("token")
    token = FOLDER / "secrets/agent/token"
    good = token.read_text()
    check(re.fullmatch(r"lagg1\.\S+\n", good) and token.stat().st_mode & 0o077 == 0, "the token is in a file that only its owner can read")
    # One that the hub does not know, as after an hour or a second use.
    token.write_text(re.sub(r"\.[\w-]+\.", "." + "x" * 43 + ".", good))
    began = time.monotonic()
    step("agent")
    wait_for("the agent says why it does not get in", lambda: "join token not recognised" in logs(AGENT))
    step("token")
    step("agent-again")
    wait_for("the hub lets the agent in", lambda: "enrolled agent for host" in logs(HUB))
    secrets = {"a token": good.split(".")[1], "the token": token.read_text().split(".")[1]}
    step("token-gone")

    browser = Browser()
    browser.log_in(PASSWORD)
    wait_for("the app's line is stored", lambda: browser.texts() == ["old 1"])
    check(time.monotonic() - began < 60, "within a minute the hub has the app's line")
    host = run("docker", "info", "--format", "{{.Name}}").strip()
    check({line["host"] for line in browser.lines(APP)} == {host}, "it has the server's name as its host")
    if LINUX:
        check(host == socket.gethostname(), "and that is this machine's name", host)
    out = step("check")
    check("hub: web page on" in out and out.endswith("401\n"), "the check in the guide shows what it says", out)
    return browser, host, secrets


def settings():
    print("\n=== How the containers are set up")
    for name in HUB, AGENT:
        config = inspect(name)["HostConfig"]
        check(config["RestartPolicy"]["Name"] == "unless-stopped", f"{name} starts again by itself", str(config["RestartPolicy"]))
        log = {"Type": "json-file", "Config": {"max-size": "10m", "max-file": "3"}}
        check(config["LogConfig"] == log, f"the log of {name} stays small", str(config["LogConfig"]))
    command = inspect(HUB)["Config"]["Cmd"]
    check("-max-size=6GiB" in command, "the size limit in .env reaches the hub", str(command))


def in_volume(*command, mode="ro"):
    """Runs a command that sees the hub's volume as /volume and the guide's copy as /copy."""
    return run(
        "docker", "run", "--rm", "--name", f"{PREFIX or 'test-'}volume",
        "-v", f"{PROJECT}_hub-data:/volume:{mode}", "-v", f"{FOLDER / 'store-copy'}:/copy:ro",
        GO_IMAGE, *command,
    )


def same_as_copy():
    out = in_volume("diff", "-r", "/volume", "/copy")
    check(out == "", "the hub's volume holds the copy, and nothing else", out)


def page(browser):
    print("\n=== The page")
    stranger = Browser()
    check(stranger.status("GET", "/") == 200, "anyone gets the page itself")
    for path in "/api/containers", f"/api/lines?container={APP}", f"/api/live?container={APP}":
        check(stranger.status("GET", path) == 401, f"no login, no {path.split('?')[0]}")
    stranger.log_in("not the password", 401)
    # As through a proxy: the public name, and the browser's word for where it comes from.
    there = {"host": "logs.example.com", "origin": "https://logs.example.com"}
    r, c = Browser().ask("POST", "/api/login", {"password": PASSWORD}, **there)
    c.close()
    check(r.status == 200 and "Secure" in r.getheader("Set-Cookie"), "a login under a public name works, for HTTPS only")
    there["host"] = "127.0.0.1:7071"
    check(Browser().status("POST", "/api/login", {"password": PASSWORD}, **there) == 403, "a proxy that changes Host is refused")

    stream, c = browser.ask("GET", f"/api/live?container={APP}")
    check(stream.status == 200 and stream.readline() == b"event: ready\n", "following starts")
    began = time.monotonic()
    say("live 1", stream=2)
    while b"live 1" not in stream.readline():
        pass
    took = time.monotonic() - began
    check(took < 2, f"a new line comes by itself, after {took:.2f} s")
    c.close()


def quiet(browser):
    print("\n=== Nobody prints")
    wait_for("the agent has read everything", lambda: count_settles(browser))
    before = counts(browser)
    time.sleep(20)  # longer than the stream's sign of life, the test is that nothing happens
    check(counts(browser) == before, "the number of stored lines stands still for 20 s", f"{before} {counts(browser)}")
    say("after the quiet")
    wait_for("the next line is stored", lambda: "after the quiet" in browser.texts())
    time.sleep(3)
    after = counts(browser)
    check(after[0] == before[0] + 1 and after[1:] == before[1:], "one line of an app adds one line, and no more", f"{before} {after}")


def counts(browser):
    return [len(browser.lines(c)) for c in (APP, HUB, AGENT)]


def count_settles(browser):
    before = counts(browser)
    time.sleep(2)
    return counts(browser) == before


def ports():
    print("\n=== What can be reached")
    bound = {p: b for p, b in inspect(HUB)["NetworkSettings"]["Ports"].items() if b}
    check(bound == {"7071/tcp": [{"HostIp": "127.0.0.1", "HostPort": "7071"}]}, "the hub publishes one port, for this machine only", str(bound))
    check(not any(inspect(AGENT)["NetworkSettings"]["Ports"].values()), "the agent publishes none")
    check(port_answers("127.0.0.1", 7071), "127.0.0.1:7071 answers")
    outside = own_address()
    for address, port in ("127.0.0.1", 7070), (outside, 7070), (outside, 7071):
        where = "this machine's own address" if address == outside else address
        check(not port_answers(address, port), f"{where}, port {port}, does not")


def stops_cleanly():
    print("\n=== Stopping")
    for name in AGENT, HUB:  # the agent first, as Compose does
        check(inspect(name)["RestartCount"] == 0 or name == AGENT, f"{name} never crashed")
        began = time.monotonic()
        run("docker", "stop", "-t", "20", name)
        took, state = time.monotonic() - began, inspect(name)["State"]
        check(took < 5 and state["ExitCode"] == 0 and not state["OOMKilled"], f"{name} stops by itself, in {took:.1f} s", str(state))


def updates(host):
    """Restarts, a new version and back, with lines printed while nothing runs."""
    lines = ["old 1", "live 1", "after the quiet"]

    def more(text):
        say(text)
        lines.append(text)

    def still_there(password, version=None):
        wait_hub()
        browser = Browser()
        browser.log_in(password)
        each_once(browser, lines)
        more(f"line {len(lines)}")
        each_once(browser, lines)
        check({line["host"] for line in browser.lines(APP)} == {host}, "the host is the same")
        check("enrolled agent" not in logs(HUB) or version is None, "the agent used its old key")
        if version:
            out = step("running-version")
            check(out == f"logs-aggregator {version}\n" * 2, f"both run {version}", out)
        return browser

    stops_cleanly()
    more("while both were stopped")
    run("docker", "start", HUB, AGENT)
    still_there(PASSWORD)

    print("\n=== Update")
    old = inspect(HUB)["Id"], inspect(AGENT)["Id"]
    step("update")
    check(not {inspect(HUB)["Id"], inspect(AGENT)["Id"]} & set(old), "both containers are new ones")
    still_there(PASSWORD, "v0.1.1")

    print("\n=== Back")
    step("rollback")
    still_there(PASSWORD, "v0.1.0")

    print("\n=== Back with a copy of the store")

    def old_version():
        # The sed line of the step before, as the guide says. No pull or up in it.
        subprocess.run(["bash", "-ec", STEPS["rollback"].splitlines()[0]], cwd=FOLDER, env=ENV, check=True)

    before = inspect(HUB)
    step("restore", ok=False)  # there is no copy yet
    after = inspect(HUB)
    check(
        after["Id"] == before["Id"] and after["State"]["Running"] and after["State"]["StartedAt"] == before["State"]["StartedAt"],
        "without a copy, the same hub goes on running",
    )
    step("copy")
    still_there(PASSWORD, "v0.1.0")
    run(*SUDO, "touch", str(FOLDER / "store-copy/of-the-first-copy"))
    step("copy")
    files = run(*SUDO, "ls", "-Ap", str(FOLDER / "store-copy")).split()
    check(
        {"logs.db", "hub.pem"} <= set(files) and "of-the-first-copy" not in files and not any(f.endswith("/") for f in files),
        "a second copy replaces the first",
        str(files),
    )
    check(not (FOLDER / "store-copy.new").exists(), "and leaves no half copy")
    still_there(PASSWORD, "v0.1.0")

    # While the hub runs, with the version unchanged. Compose then has no reason to replace the
    # running hub, so only "docker compose stop" frees the volume that the restore deletes.
    step("restore")
    same_as_copy()
    step("restore-start")
    still_there(PASSWORD, "v0.1.0")

    # While the hub runs a newer version.
    step("update")
    still_there(PASSWORD, "v0.1.1")
    old_version()
    step("restore")
    same_as_copy()
    step("restore-start")
    still_there(PASSWORD, "v0.1.0")

    # After a crash, which leaves a log beside the store.
    run("docker", "kill", HUB)
    files = in_volume("ls", "/volume").split()
    check("logs.db-wal" in files, "a killed hub leaves logs.db-wal", str(files))
    in_volume("sh", "-c", "head -c 4096 /dev/urandom >> /volume/logs.db-wal", mode="rw")
    step("restore")
    same_as_copy()
    # A restore that breaks off right after it has deleted the volume: the guide's own commands
    # up to that one, and then the whole block again.
    block = STEPS["restore"].splitlines()
    (cut,) = [i for i, line in enumerate(block) if line.startswith("docker volume rm ")]
    broken = "\n".join(block[: cut + 1]).removesuffix(" &&") + "\n"
    run("bash", "-ec", stand_in(broken), cwd=FOLDER)
    left = run("docker", "volume", "ls", "-q", "--filter", f"name={PROJECT}_hub-data")
    check(not left.strip(), "a restore that breaks off there leaves no volume", left)
    step("restore")
    same_as_copy()
    step("restore-start")
    still_there(PASSWORD, "v0.1.0")

    print("\n=== Another password")
    set_password("new-password", PASSWORD_2)
    wait_hub()
    Browser().log_in(PASSWORD, 401)
    return still_there(PASSWORD_2)


def new_key(host):
    print("\n=== The agent loses its key")
    run("docker", "rm", "-f", AGENT)
    run("docker", "volume", "rm", f"{PROJECT}_agent-data")
    step("token")
    step("agent")
    wait_for("the agent says why", lambda: "already has an enrolled agent" in logs(AGENT))
    revoke = re.search(r"`(docker compose exec hub hub revoke) \"NAME\"`", GUIDE)[1]
    run(*revoke.split(), host, cwd=FOLDER)
    step("token")
    step("agent-again")
    wait_for("the agent is back", lambda: "enrolled agent for host" in logs(HUB))
    step("token-gone")


def no_secret_shows(secrets, browser):
    print("\n=== Secrets")
    step("logs")
    hash_line = run(*SUDO, "cat", str(FOLDER / "secrets/hub/login")).strip()
    salt, key = hash_line.split("$")[2:]
    secrets |= {"the password": PASSWORD, "the new password": PASSWORD_2, "its salt": salt, "its hash": key}
    secrets["the session"] = browser.cookie.split("=", 1)[1]
    places = {"what the commands showed": "".join(printed)}
    for name in HUB, AGENT:
        places[f"the log of {name}"] = logs(name)
        places[f"the settings of {name}"] = json.dumps(inspect(name))
        places[f"the stored lines of {name}"] = json.dumps(browser.lines(name))
    for name in "compose.yaml", ".env", ".env.old":
        places[name] = (FOLDER / name).read_text()
    for where, text in places.items():
        check(not [what for what, secret in secrets.items() if secret in text], f"none in {where}")


def clean_up():
    run("docker", "rm", "-f", APP, ok=False)
    if (FOLDER / ".env").exists():
        run("docker", "compose", "down", "-v", "--remove-orphans", ok=False, cwd=FOLDER)
    subprocess.run([*SUDO, "rm", "-r", str(HOME)], check=False)


def main():
    left = run("docker", "ps", "-aq", "--filter", f"name={PROJECT}-") + run("docker", "volume", "ls", "-q", "--filter", f"name={PROJECT}_")
    assert not left.strip(), f"there are containers or volumes of {PROJECT} already; this test would delete them"
    try:
        images_hold_no_secret()
        install()
        browser, host, secrets = agent_enrolls()
        settings()
        page(browser)
        ports()
        quiet(browser)
        browser = updates(host)
        new_key(host)
        no_secret_shows(secrets, browser)
        mine = set(STEPS) - SETUP_STEPS - UPDATE_STEPS
        check(ran == mine, "every step of the guide but those of the two scripts was run", str(mine ^ ran))
    except BaseException:
        # Only names of containers and messages about the two programs themselves.
        if os.environ.get("CI"):
            for name in HUB, AGENT:
                print(f"\n--- the log of {name}\n{run('docker', 'logs', '--tail', '40', name, ok=False)}")
        raise
    finally:
        clean_up()
    print("\nEverything the guide promises holds.")


if __name__ == "__main__":
    main()
