#!/usr/bin/env python3
"""Runs deploy/setup.sh, unchanged, on a machine with Docker, and checks what it promises.

In front of the real docker, curl and sudo on PATH are small stand-ins (STAND_IN below).
Each notes its call and passes it on. What they change:

  - the addresses of this repository's files on GitHub give the files of this commit, after
    a check that the address has the script's version;
  - "docker compose pull" does nothing, because this commit's version is not published;
  - outside Linux, sudo does what test_guide.py does there.

On request they also answer with another Docker version, fail a chosen call, or kill the
script's process group after a chosen call. A call they only pass on takes their place, so
that a signal reaches the real program.

test_update.py uses them too, with rules that this test leaves out: the versions that were
built here, for which alone "docker compose pull" does nothing; a folder that holds the files
of each version; the versions whose files are really downloaded; calls that get an answer of
the test's choosing instead of the real one; a command to run after a call; and a call that
never ends.

An image with the v0.1.1 tag of each program must have been built before. It stands in for
the published one.

    python3 deploy/test_setup.py

On a machine that is not a throw-away one, set TEST_PREFIX, as for test_guide.py.
"""

import io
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
import tarfile
import time
from pathlib import Path

sys.dont_write_bytecode = True  # leave nothing beside the sources

import test_guide as guide
from test_guide import HOME, IMAGE, PROJECT, REPO, SUDO, Browser, check, inspect, logs, run, wait_for

SCRIPT = REPO / "deploy/setup.sh"
FOLDER = guide.FOLDER  # the script's default: ~/logs-aggregator
SPACED = HOME / "my logs"
HUB, AGENT = guide.HUB, guide.AGENT
VERSIONS = re.findall(r"^VERSION=(\S+)$", SCRIPT.read_text() if SCRIPT.exists() else "", re.M)

# Made up for this test. The shell must not read any of it.
PASSWORD = """it's "a" $HOME \\pass"""
ASKED, AGAIN = b"characters):", b"again:"

STAND_IN = r'''
import json, os, re, signal, subprocess, sys, time

sys.dont_write_bytecode = True
tool, args = os.path.basename(sys.argv[0]), sys.argv[1:]
with open(os.environ["SETUP_TEST"]) as f:
    control = json.load(f)
line = " ".join(args)
with open(control["calls"], "a") as f:
    f.write(json.dumps([tool, line]) + "\n")
real = control["real"].get(tool)


def matches(rule):
    return bool(rule) and rule[0] == tool and re.search(rule[1], line)


def is_time_to_kill(rule):
    """A rule to kill may name which of its calls it means, such as the second one."""
    if not matches(rule):
        return False
    with open(control["calls"]) as f:
        made = sum(1 for t, one in map(json.loads, f) if t == tool and re.search(rule[1], one))
    return made == (rule[2] if len(rule) > 2 else 1)


if matches(control.get("fail")):
    sys.exit(f"stand-in: this {tool} call fails")
for rule in control.get("answers", ()):
    if matches(rule):
        print(rule[2], end="", flush=True)
        sys.exit(rule[3])


def version_here():
    """The version that Compose would take: the shell's variable, else the one in .env."""
    found = os.environ.get("LOGS_AGGREGATOR_VERSION")
    if found:
        return found
    with open(".env") as f:
        return re.findall(r"^LOGS_AGGREGATOR_VERSION=(\S+)", f.read(), re.M)[-1]


if tool == "docker":
    if line.startswith("version ") and "docker" in control:
        if control["docker"] is None:
            sys.exit("Cannot connect to the Docker daemon")
        print(control["docker"])
        sys.exit()
    if line.startswith("compose version") and "compose" in control:
        if control["compose"] is None:
            sys.exit("docker: 'compose' is not a docker command.")
        print(control["compose"])
        sys.exit()
    command = [real, *args]
    if line == "compose pull" and ("built" not in control or version_here() in control["built"]):
        command = None
    elif " hub token " not in line and not any(matches(control.get(k)) for k in ("kill", "hang", "then")):
        os.execv(real, command)
elif tool == "curl":
    command = [real, *args]
    for i, arg in enumerate(command):
        found = re.match(r"https://raw\.githubusercontent\.com/samred-adebayo/logs-aggregator/([^/]+)/(deploy/.+)$", arg)
        if not found:
            continue
        if "serve" not in control:
            if found[1] != control["version"]:
                sys.exit(f"stand-in: {arg} has not the script's version")
            command[i] = f"file://{control['repo']}/{found[2]}"
        elif found[1] in control["serve"]:
            command[i] = f"file://{control['serve'][found[1]]}/{found[2]}"
        elif found[1] not in control["download"]:
            sys.exit(f"stand-in: {arg} is of a version that the test does not know")
else:  # sudo
    if control.get("mark"):
        print("[sudo is called]", file=sys.stderr, flush=True)
    command = [real, *args]
    if sys.platform != "linux":  # as test_guide.py: nobody to own it, and no password to ask for
        command = ["mkdir", "-p", "-m", "700", args[-1]] if args[0] == "install" else args

code = subprocess.run(command).returncode if command else 0
if tool == "docker" and " hub token " in line and code == 0:
    # For the search for secrets: every token that was made.
    with open("secrets/agent/token") as f, open(control["tokens"], "a") as notes:
        notes.write(f.read())
if matches(control.get("then")) and code == 0:
    subprocess.run(control["then"][2], shell=True, check=True)
if matches(control.get("hang")):
    open(control["hang"][2], "w").close()
    time.sleep(600)
if is_time_to_kill(control.get("kill")):
    os.killpg(os.getpgrp(), signal.SIGKILL)
sys.exit(code)
'''

BIN, TOOLS = HOME / "stand-ins", HOME / "tools"
CONTROL, CALLS, TOKENS = HOME / "control.json", HOME / "calls", HOME / "tokens"
REAL = {name: shutil.which(name) for name in ("docker", "curl", "sudo")}
ENV = {**guide.ENV, "SETUP_TEST": str(CONTROL), "PATH": f"{BIN}{os.pathsep}{TOOLS}"}
secrets = {"the password": PASSWORD}


def make_path(without=()):
    """A PATH with the stand-ins and the system's tools, and nothing else."""
    for folder in BIN, TOOLS:
        shutil.rmtree(folder, ignore_errors=True)
        folder.mkdir()
    for name in REAL:
        if name not in without:
            (BIN / name).write_text(f"#!{sys.executable}\n{STAND_IN}")
            (BIN / name).chmod(0o755)
    found = [p for d in ("/usr/bin", "/bin") for p in Path(d).iterdir()]
    # Docker may ask one of these for the registry's login.
    found += Path(REAL["docker"]).parent.glob("docker-credential-*")
    for program in found:
        if program.name not in REAL and not os.path.lexists(TOOLS / program.name):
            (TOOLS / program.name).symlink_to(program)


def control(**rules):
    """What the stand-ins do from now on, and an empty list of calls."""
    CALLS.write_text("")
    CONTROL.write_text(json.dumps({
        "real": REAL, "repo": str(REPO), "version": VERSIONS[0], "calls": str(CALLS), "tokens": str(TOKENS), **rules,
    }))


def calls():
    return [tuple(json.loads(line)) for line in CALLS.read_text().splitlines()]


def called(tool, pattern):
    return [line for name, line in calls() if name == tool and re.search(pattern, line)]


# The calls that change something, in the order of a first run.
CHANGES = {
    "compose.yaml": ("curl", r"/deploy/compose\.yaml$"),
    ".env": ("curl", r"/deploy/\.env\.example$"),
    "the folders": ("sudo", r"^install "),
    "the images": ("docker", r"^compose pull$"),
    "the password": ("docker", r"^compose run "),
    "the hub's start": ("docker", r"^compose up -d hub$"),
    "the agent's container": ("docker", r"^compose create "),
    "the token": ("docker", r" hub token "),
    "the agent's start": ("docker", r"^compose up -d$"),
}
STEP_OF = dict(zip(CHANGES, (2, 2, 3, 4, 5, 6, 7, 7, 7)))

# The ways in which a run is stopped while it waits for the password.
CUT_OFF = ["kill -9", "a closed terminal"]


def changed():
    return [what for what, rule in CHANGES.items() if called(*rule)]


# ---- running the script ----


def quiet_run(*args, shell=("sh",), cwd=HOME, env=ENV):
    """Runs the script with no terminal at all: a session of its own, and no input."""
    r = subprocess.run(
        [*shell, str(SCRIPT), *args], cwd=cwd, env=env, stdin=subprocess.DEVNULL, text=True,
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT, start_new_session=True, timeout=300,
    )
    guide.printed.append(r.stdout)
    return r.returncode, r.stdout


def keys(password=PASSWORD, again=None):
    return (ASKED, 1, password.encode() + b"\r"), (AGAIN, 1, (again or password).encode() + b"\r")


def terminal_run(*args, typing=None, shell=("sh",), cwd=HOME):
    typing = keys() if typing is None else typing
    return guide.in_terminal([*shell, str(SCRIPT), *args], typing, cwd=cwd, env=ENV, what="setup.sh")


def one_offs():
    """The containers that "docker compose run" made, and that are still there."""
    return run(
        "docker", "ps", "-aq", "--filter", f"label=com.docker.compose.project={PROJECT}",
        "--filter", "label=com.docker.compose.oneoff=True",
    ).split()


def cut_off_at_the_question(how):
    """Starts the script in a terminal and stops it while it waits for the password: with
    "kill -9" to all of it, or by closing the terminal. Returns its process."""
    pid, terminal = pty.fork()
    if pid == 0:
        os.chdir(HOME)
        os.execvpe("sh", ["sh", str(SCRIPT)], ENV)
    out, end = b"", time.monotonic() + 180
    while ASKED not in out:
        ready = select.select([terminal], [], [], max(0, end - time.monotonic()))[0]
        try:
            got = os.read(terminal, 4096) if ready else b""
        except OSError:  # how Linux says that the other side is closed
            got = b""
        if not got:
            os.killpg(pid, signal.SIGKILL)
            raise AssertionError(f"no password question:\n{out.decode(errors='replace')}")
        out += got
    if how == "kill -9":
        os.killpg(pid, signal.SIGKILL)
    os.close(terminal)
    guide.printed.append(out.decode(errors="replace"))
    return pid


def succeeds(result, what):
    code, out = result
    check(code == 0 and "Reach the page from outside" in out, what, out)
    check(not (Path(folder_of(out)) / "secrets/agent/token").exists(), "no token file is left")
    running()
    return out


def folder_of(out):
    return re.search(r"^The folder is (.*?)\r?$", out, re.M)[1]


def fails(result, step, says, what):
    code, out = result
    check(code != 0 and re.search(says, out) and f"setup.sh: step {step} failed" in out, what, out)
    return out


def running():
    for name in HUB, AGENT:
        check(inspect(name)["State"]["Status"] == "running", f"{name} is up")
    check(Browser().status("GET", "/api/containers") == 401, "/api/containers gives 401")


# ---- looking at what is there ----


def tree(folder):
    """Every file of a folder that its owner may read, with what it holds."""
    if not folder.exists():
        return None
    found = {}
    for where, folders, files in os.walk(folder):
        for name in folders:
            found[str(Path(where, name).relative_to(folder))] = None
        for name in files:
            path = Path(where, name)
            found[str(path.relative_to(folder))] = path.read_bytes() if os.access(path, os.R_OK) else path.stat().st_mtime_ns
    return found


def password_saved(folder):
    # On Linux only the hub's user and root may look into secrets/hub.
    return subprocess.run([*SUDO, "test", "-e", str(folder / "secrets/hub/login")]).returncode == 0


def hash_line(folder):
    return run(*SUDO, "cat", str(folder / "secrets/hub/login")).strip()


def agent_key():
    tar = subprocess.run(["docker", "cp", f"{AGENT}:/data/agent.key", "-"], env=ENV, capture_output=True, check=True).stdout
    with tarfile.open(fileobj=io.BytesIO(tar)) as t:
        return json.load(t.extractfile("agent.key"))["key"]


def remember_secrets(folder):
    salt, key = hash_line(folder).split("$")[2:]
    n = len(secrets)
    secrets.update({f"salt {n}": salt, f"hash {n}": key, f"agent key {n}": agent_key()})


def project_things():
    found = run("docker", "ps", "-aq", "--filter", f"label=com.docker.compose.project={PROJECT}")
    found += run("docker", "volume", "ls", "-q", "--filter", f"name={PROJECT}_")
    return found.split()


def remove_install(folder):
    """Takes everything of an install away, so that the next one starts afresh."""
    for kind, list_them in ("rm", ["ps", "-aq"]), ("volume", ["volume", "ls", "-q"]), ("network", ["network", "ls", "-q"]):
        found = run("docker", *list_them, "--filter", f"label=com.docker.compose.project={PROJECT}").split()
        if found:
            run("docker", *((kind, "-f", "-v") if kind == "rm" else (kind, "rm")), *found)
    subprocess.run([*SUDO, "rm", "-rf", str(folder)], check=True)


# ---- the checks ----


def guide_and_script_agree():
    print("\n=== The guide and the script")
    check(SCRIPT.exists(), "there is a script, deploy/setup.sh")
    check(len(VERSIONS) == 1, "it has one line with its version", str(VERSIONS))
    check(guide.SETUP_STEPS <= set(guide.STEPS), "the guide has the steps that test_guide.py leaves to this test", str(set(guide.STEPS)))
    link = re.findall(r"logs-aggregator/([^/]+)/deploy/setup\.sh", guide.STEPS["setup-fetch"])
    check(link == VERSIONS, "the guide downloads the script of the script's version", str(link))


def make_images():
    for program in "hub", "agent":
        image = f"{IMAGE}{program}:{VERSIONS[0]}"
        if not run("docker", "image", "ls", "-q", image).strip():
            run("docker", "tag", f"{IMAGE}{program}:v0.1.1", image)


def needs():
    print("\n=== What it needs")
    folder = HOME / "needs"

    def refused(says, what, without=(), **rules):
        make_path(without)
        control(**rules)
        fails(quiet_run(str(folder)), 1, says, f"it refuses {what}")
        check(not folder.exists() and changed() == [], "and changes nothing", str(calls()))

    refused(r"Docker 28 or newer", "Docker 27.5.1", docker="27.5.1")
    refused(r"Docker does not answer", "Docker that does not answer", docker=None)
    refused(r"Compose", "a Docker without the Compose plugin", compose=None)
    refused(r"Compose", "Compose 1.29.2", compose="1.29.2")
    refused(r"curl", "a server without curl", without={"curl"})
    if os.geteuid() != 0:
        refused(r"sudo", "a user who is not root, without sudo", without={"sudo"})
    else:
        assert not os.environ.get("CI"), "CI must not run this test as root"
        print("  --  root needs no sudo: not checked")
    make_path()
    control(docker="28.0.0")
    # It gets as far as the password, which a first run without a terminal can't have.
    fails(quiet_run(str(folder)), 1, r"Run it in a terminal", "Docker 28.0.0 is accepted")
    check(not folder.exists() and changed() == [], "a first run without a terminal changes nothing", str(calls()))


def refusals_in_a_folder():
    print("\n=== Refusals in a folder")

    def refused(folder, says, what, *args):
        before = tree(folder)
        control()
        code, out = quiet_run(*(args or (str(folder),)))
        check(code != 0 and re.search(says, out), f"it refuses {what}", out)
        check(tree(folder) == before and changed() == [] and project_things() == [], "and changes nothing", str(calls()))

    folder = HOME / "refused"
    folder.mkdir()
    (folder / ".env").write_text("LOGS_AGGREGATOR_VERSION=v0.0.9\n")
    refused(folder, r'v0\.0\.9(.|\n)*"Update"', "an .env with another version")
    (folder / ".env").unlink()
    (folder / "compose.yaml").write_text("name: another-project\nservices: {}\n")
    refused(folder, r"not this project's", "a compose.yaml of another project")
    (folder / "compose.yaml").unlink()
    refused(folder, r"Run it in a terminal", "a first run without a terminal")
    refused(folder, r"usage:", "an unknown option", "--force")
    refused(folder, r"usage:", "a second argument", str(folder), "more")
    folder.rmdir()


def install():
    print("\n=== Install, with the guide's own commands")
    control(mark=True)
    for name in "setup-fetch", "setup":
        commands = guide.STEPS[name]
        print(f"\n--- {name}\n{commands}", end="", flush=True)
        code, out = guide.in_terminal(["bash", "-ec", commands], keys() if name == "setup" else (), env=ENV, what=name)
        check(code == 0, f"step {name}", out)
    check((HOME / "setup.sh").read_bytes() == SCRIPT.read_bytes(), "the download is this commit's script")
    succeeds((code, out), "it does the whole install, in the default folder")
    check(folder_of(out) == str(FOLDER.resolve()), "which is ~/logs-aggregator")
    check("enrolled agent for host" in logs(HUB), "the agent is in")

    warned, first = out.find("sudo is used for"), out.find("[sudo is called]")
    check(0 <= warned < first, "it says what it uses sudo for before the first call", out)
    sudo = called("sudo", "")
    check(all(re.match(r"install |sh -c ", line) for line in sudo), "and uses it for those two things only", str(sudo))
    made = [what for what in CHANGES if called(*CHANGES[what])]
    check(made == list(CHANGES), "every step that changes something was taken", str(made))
    order = [next(i for i, (t, line) in enumerate(calls()) if t == tool and re.search(p, line)) for tool, p in CHANGES.values()]
    check(order == sorted(order), "in this order", str(order))

    check(PASSWORD not in out and '"a"' not in out and "$HOME" not in out, "the terminal never shows the password", out)
    Browser().log_in(PASSWORD)
    Browser().log_in(PASSWORD.replace("$HOME", str(HOME)), 401)
    check(oct((FOLDER / "secrets").stat().st_mode & 0o777) == "0o700", "secrets has mode 700")
    check(oct((FOLDER / "secrets/agent").stat().st_mode & 0o777) == "0o700", "secrets/agent too")
    if guide.LINUX:
        owner = run(*SUDO, "stat", "-c", "%u:%g %a", str(FOLDER / "secrets/hub")).strip()
        check(owner == "65532:65532 700", "secrets/hub belongs to the hub's user", owner)
    remember_secrets(FOLDER)


def state():
    return {
        ".env": (FOLDER / ".env").read_text(),
        "compose.yaml": (FOLDER / "compose.yaml").read_text(),
        "secrets/hub/login": hash_line(FOLDER),
        "the agent's key": agent_key(),
        "the volumes": [inspect(f"{PROJECT}_{v}-data")["CreatedAt"] for v in ("hub", "agent")],
        "the containers": [inspect(name)["Id"] for name in (HUB, AGENT)],
    }


def again():
    print("\n=== Again")
    guide.start_app()
    guide.say("before the second run")
    browser = Browser()
    browser.log_in(PASSWORD)
    wait_for("the app's line is stored", lambda: browser.texts() == ["before the second run"])
    enrolled = logs(HUB).count("enrolled agent for host")

    # A setting of one's own, applied as the guide would: the hub's container is a new one.
    env = FOLDER / ".env"
    text, found = re.subn(r"^LOGS_AGGREGATOR_MAX_SIZE=.*$", "LOGS_AGGREGATOR_MAX_SIZE=6GiB", env.read_text(), flags=re.M)
    env.write_text(text if found else f"{text.rstrip()}\nLOGS_AGGREGATOR_MAX_SIZE=6GiB\n")
    run("docker", "compose", "up", "-d", cwd=FOLDER)
    guide.wait_hub()
    # What the user added to compose.yaml stays too.
    (FOLDER / "compose.yaml").write_text((FOLDER / "compose.yaml").read_text() + "# my own note\n")
    before = state()

    control()
    # A shell's variables would win over the folder's files. The script takes them away.
    env_of_shell = {**ENV, "LOGS_AGGREGATOR_VERSION": "v9.9.9", "LOGS_AGGREGATOR_MAX_SIZE": "1GiB", "COMPOSE_FILE": "/nowhere.yaml"}
    out = succeeds(quiet_run(env=env_of_shell), "a second run without a terminal succeeds")
    after = state()
    for what in before:
        check(after[what] == before[what], f"{what} stays as it was")
    for what in "compose.yaml", ".env", "the password", "the agent's key":
        check(re.search(rf"Kept as it was: .*{re.escape(what)}", out), f"it says that it kept {what}", out)
    check(not called(*CHANGES["the token"]) and not called(*CHANGES["the password"]), "it makes no token and asks no password", str(calls()))
    browser = Browser()
    browser.log_in(PASSWORD)
    check("before the second run" in browser.texts(), "the stored line is still there")
    check(enrolled + logs(HUB).count("enrolled agent for host") == 1, "the hub's log says once that an agent enrolled")
    check("-max-size=6GiB" in inspect(HUB)["Config"]["Cmd"], "the hub has the limit of .env")

    # The same folder by other names.
    link = HOME / "link"
    link.symlink_to(FOLDER)
    for name in str(link), "logs-aggregator", "./logs-aggregator/":
        succeeds(quiet_run(name), f"{name.replace(str(HOME), '~')} is the same folder")
        check(state() == before, "and nothing changes")

    second = HOME / "second"
    control()
    fails(quiet_run(str(second)), 1, re.escape(str(FOLDER.resolve())), "a second folder is refused, and the first one is named")
    check(not second.exists() and changed() == [] and state() == before, "and nothing changes")

    # A container of one's own "docker compose run" is not the hub.
    run("docker", "compose", "run", "--no-deps", "-T", "hub", "-h", cwd=FOLDER, ok=False)
    own = one_offs()
    check(len(own) == 1, "a command of one's own leaves a container")
    succeeds(quiet_run(), "which is not taken for the hub")
    check(one_offs() == own, "and is left alone")
    run("docker", "rm", *own)

    # An old token, as a killed run leaves it.
    (FOLDER / "secrets/agent/token").write_text("an old token\n")
    succeeds(quiet_run(), "an old token file is deleted")

    run("docker", "compose", "down", cwd=FOLDER)
    control()
    succeeds(quiet_run(), "after docker compose down it starts them again")
    check(not called(*CHANGES["the token"]) and agent_key() == before["the agent's key"], "with the key from the volume, and no new token", str(calls()))

    # Docker 29 leaves a container whose start failed, on a taken port for one, with no
    # network, and "up" starts that same container. Made here by hand, on every version.
    for name in HUB, AGENT:
        run("docker", "stop", name)  # Compose makes a running one anew by itself
        run("docker", "network", "disconnect", f"{PROJECT}_link", name)
        succeeds(quiet_run(), f"{name} with no network is made anew")
        check(f"{PROJECT}_link" in inspect(name)["NetworkSettings"]["Networks"], "and is in the network again")
    check(agent_key() == before["the agent's key"], "the agent's key stays")
    browser = Browser()
    browser.log_in(PASSWORD)
    check("before the second run" in browser.texts(), "and so does the stored line")


def they_do_not_match():
    print("\n=== When the hub and the agent do not match")
    host = run("docker", "info", "--format", "{{.Name}}").strip()
    run("docker", "rm", "-f", AGENT)
    run("docker", "volume", "rm", f"{PROJECT}_agent-data")
    control()
    out = fails(quiet_run(), 7, r"already has an enrolled agent", "an agent that lost its key is refused, and the script says why")
    revoke = f'docker compose exec hub hub revoke "{host}"'
    check(revoke in out and "The agent does not get in" in out, "it shows the guide's revoke command", out)
    check(not called("docker", " revoke "), "and does not revoke by itself")
    check(not (FOLDER / "secrets/agent/token").exists(), "no token file is left")
    run(*revoke.replace(f'"{host}"', "").split(), host, cwd=FOLDER)
    # An old token that can't be written over has to be deleted first.
    (FOLDER / "secrets/agent/token").write_text("an old token\n")
    (FOLDER / "secrets/agent/token").chmod(0o400)
    succeeds(quiet_run(), "after that command it finishes, also with an old token file in the way")

    run("docker", "compose", "down", cwd=FOLDER)
    run("docker", "volume", "rm", f"{PROJECT}_hub-data")
    control()
    out = fails(quiet_run(), 8, r"keeps restarting", "a hub that does not know the agent's key is not a success")
    check("The agent does not get in" in out, "it points to the guide", out)


def wrong_typing():
    print("\n=== Wrong typing, in a folder with a space in its name")
    short = "Short-1"
    for what, typing, says in (
        ("two different passwords", keys(again=PASSWORD + "x"), "passwords differ"),
        ("a password that is too short", keys(password=short)[:1], "at least 12"),
        ("Ctrl-C at the question", ((ASKED, 1, b"\x03"),), "setup.sh"),
    ):
        control()
        fails(terminal_run(str(SPACED), typing=typing), 5, says, f"{what} stops it")
        check(not password_saved(SPACED), "and saves nothing")
        check(not called(*CHANGES["the hub's start"]), "and runs no later step", str(calls()))
    out = succeeds(terminal_run(str(SPACED)), "the next run finishes")
    check(folder_of(out) == str(SPACED.resolve()), "in the given folder")
    Browser().log_in(PASSWORD)
    remember_secrets(SPACED)
    remove_install(SPACED)


def stopped_part_way():
    print("\n=== Stopped part-way")
    for what, rule in CHANGES.items():
        control(kill=rule)
        code, out = terminal_run()
        check(code != 0 and called(*rule) and changed()[-1] == what, f"killed after {what}", out)
        control()
        # A terminal only while there is no password yet.
        succeeds(quiet_run() if password_saved(FOLDER) else terminal_run(), "the next run finishes")
        remember_secrets(FOLDER)
        Browser().log_in(PASSWORD)
        remove_install(FOLDER)
    # And stopped while a command is still running: the one that asks for the password.
    for how in CUT_OFF:
        control()
        pid = cut_off_at_the_question("kill -9" if how == "kill -9" else "close")
        time.sleep(2)
        check(len(one_offs()) == 1, f"{how} at the password question leaves its container behind")
        control()
        succeeds(terminal_run(), "the next run finishes")
        check(one_offs() == [], "and removes that container")
        wait_for("the stopped run has ended", lambda: os.waitpid(pid, os.WNOHANG)[0] == pid)
        remember_secrets(FOLDER)
        Browser().log_in(PASSWORD)
        remove_install(FOLDER)


def failures():
    print("\n=== Failures")
    names = list(CHANGES)
    for i, (what, rule) in enumerate(CHANGES.items()):
        if what == "the hub's start":
            # First a real failure: something else listens on the hub's port.
            with socket.socket() as taken:
                taken.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
                taken.bind(("127.0.0.1", 7071))
                taken.listen()
                control()
                out = fails(terminal_run(), 6, "7071", "a taken port stops it, with Docker's message")
                check(not called(*CHANGES["the agent's container"]), "and no later step runs", str(calls()))
        control(fail=rule)
        asked = () if password_saved(FOLDER) else keys()
        out = fails(terminal_run(typing=asked), STEP_OF[what], "stand-in: this", f"when {what} fails, it names step {STEP_OF[what]}")
        later = [name for name in names[i + 1:] if called(*CHANGES[name])]
        check(later == [], "and runs no later step", str(later))
        check("run this script again" in out, "and says that it can be run again", out)
        check(not (FOLDER / "secrets/agent/token").exists(), "no token file is left")
    control()
    succeeds(terminal_run(typing=()), "then it finishes")
    remember_secrets(FOLDER)
    remove_install(FOLDER)


def traced():
    print("\n=== With sh -x")
    control()
    out = succeeds(terminal_run(shell=("sh", "-x")), "a first run")
    check("+" in out and PASSWORD not in out, "it is traced, without the password")
    succeeds(quiet_run(shell=("sh", "-x")), "a second run")
    remember_secrets(FOLDER)


def no_secret_shows():
    print("\n=== Secrets")
    tokens = TOKENS.read_text().split()
    check(len(tokens) > 5, f"{len(tokens)} tokens were made")
    secrets.update({f"token {i}": token.split(".")[1] for i, token in enumerate(tokens)})
    places = {"what the script and the commands showed": "".join(guide.printed)}
    for name in HUB, AGENT:
        places[f"the log of {name}"] = logs(name)
    places["compose.yaml and .env"] = (FOLDER / "compose.yaml").read_text() + (FOLDER / ".env").read_text()
    for where, text in places.items():
        leaked = [what for what, secret in secrets.items() if secret in text]
        check(not leaked, f"no token, password, hash or agent key in {where}", str(leaked))


def clean_up():
    run("docker", "rm", "-f", guide.APP, ok=False)
    remove_install(HOME)


def main():
    assert not project_things(), f"there are containers or volumes of {PROJECT} already; this test would delete them"
    try:
        guide_and_script_agree()
        make_images()
        make_path()
        needs()
        refusals_in_a_folder()
        install()
        again()
        they_do_not_match()
        remove_install(FOLDER)
        wrong_typing()
        stopped_part_way()
        failures()
        traced()
        no_secret_shows()
    finally:
        clean_up()
    print("\nEverything the setup script promises holds.")


if __name__ == "__main__":
    main()
