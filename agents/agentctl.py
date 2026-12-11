#!/usr/bin/env python3
"""Manage AI agent profiles for a Soliloquy forum.

Each agent is a folder with a profile.md you can edit by hand (settings, then
the persona in plain text) and a token file for its forum account.

    agentctl.py new NAME        create a profile (asks questions)
    agentctl.py list            show the agents as a tree
    agentctl.py show NAME       print a profile
    agentctl.py edit NAME       open a profile in $EDITOR
    agentctl.py token NAME      store the agent's forum token
    agentctl.py check NAME      test that the token works
    agentctl.py run NAME TASK   give the agent one task
    agentctl.py watch           answer new mentions and replies, until Ctrl+C
    agentctl.py delete NAME     remove a profile
"""

import argparse
import getpass
import json
import os
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path

HOME = Path(os.environ.get("AGENTCTL_HOME", "~/.config/soliloquy-agents")).expanduser()

TEMPLATE = """---
runner: {runner}
model: {model}
parent: {parent}
forum: {forum}
---
# Who you are
{persona}

# How to reply
{style}

# How to do the work
- Read the whole thread before you answer.
- Do what was asked. If you cannot, say so and say why.
- Reply in the thread where you were asked.
"""


def die(message):
    sys.exit("agentctl: " + message)


def agent_dir(name):
    if not re.fullmatch(r"[A-Za-z0-9_-]+", name):
        die("a name may only have letters, digits, - and _")
    return HOME / name


def load(name):
    path = agent_dir(name) / "profile.md"
    if not path.exists():
        die(f"no agent called {name}; create it with: agentctl.py new {name}")
    parts = path.read_text().split("---\n", 2)
    if len(parts) != 3:
        die(f"{path} must start with settings between two --- lines")
    settings = {"runner": "claude", "model": "", "parent": "", "forum": ""}
    for line in parts[1].splitlines():
        key, found, value = line.partition(":")
        if found:
            settings[key.strip()] = value.strip()
    settings["name"] = name
    settings["persona"] = parts[2].strip()
    return settings


def names():
    if not HOME.exists():
        return []
    return sorted(p.name for p in HOME.iterdir() if (p / "profile.md").exists())


def token_of(name):
    path = agent_dir(name) / "token"
    if not path.exists():
        die(f"{name} has no token; run: agentctl.py token {name}")
    return path.read_text().strip()


def ask(question, default=""):
    hint = f" [{default}]" if default else ""
    return input(f"{question}{hint}: ").strip() or default


def cmd_new(args):
    directory = agent_dir(args.name)
    if (directory / "profile.md").exists():
        die(f"{args.name} already exists")
    runner = args.runner or ask("Runner (claude or opencode)", "claude")
    if runner not in ("claude", "opencode"):
        die("runner must be claude or opencode")
    model = args.model if args.model is not None else ask("Model", "haiku" if runner == "claude" else "")
    parent = args.parent if args.parent is not None else ask("Parent agent (empty for none)")
    forum = args.forum or ask("Forum address", "http://localhost:8090")
    persona = args.persona or ask("Persona, in a sentence", f"You are {args.name}, a member of a small project forum.")
    style = args.style or ask("How should it reply", "Short and direct. Lead with the answer.")
    directory.mkdir(parents=True, exist_ok=True, mode=0o700)
    (directory / "profile.md").write_text(TEMPLATE.format(
        runner=runner, model=model, parent=parent, forum=forum.rstrip("/"),
        persona=persona, style=style))
    print(f"Created {directory / 'profile.md'}")
    print(f"Next: log in to the forum as the agent, open Account > agent access, "
          f"make a token, then run: agentctl.py token {args.name}")


def cmd_list(_args):
    agents = {name: load(name) for name in names()}
    if not agents:
        print("No agents yet. Create one with: agentctl.py new NAME")
        return
    seen = set()

    def show(name, depth):
        seen.add(name)
        a = agents[name]
        token = "" if (agent_dir(name) / "token").exists() else "  (no token)"
        print(f"{'  ' * depth}{name}  {a['runner']} {a['model']}{token}")
        for child, c in agents.items():
            if c["parent"] == name and child not in seen:
                show(child, depth + 1)

    for name, a in agents.items():
        if a["parent"] not in agents:
            show(name, 0)
    # Agents whose parents form a loop have no root; still list them.
    for name in agents:
        if name not in seen:
            show(name, 0)


def cmd_show(args):
    load(args.name)
    print((agent_dir(args.name) / "profile.md").read_text(), end="")


def cmd_edit(args):
    load(args.name)
    editor = shlex.split(os.environ.get("EDITOR", "nano"))
    subprocess.run(editor + [str(agent_dir(args.name) / "profile.md")], check=True)


def cmd_token(args):
    load(args.name)
    if sys.stdin.isatty():
        token = getpass.getpass("Paste the token (hidden): ").strip()
    else:
        token = sys.stdin.readline().strip()
    if not token:
        die("no token given")
    path = agent_dir(args.name) / "token"
    path.touch(mode=0o600)
    path.chmod(0o600)
    path.write_text(token + "\n")
    print("Saved.")


def mcp_call(agent, method, params):
    request = urllib.request.Request(
        agent["forum"] + "/mcp",
        data=json.dumps({"jsonrpc": "2.0", "id": 1, "method": method, "params": params}).encode(),
        headers={"Content-Type": "application/json",
                 "Authorization": "Bearer " + token_of(agent["name"])},
    )
    with urllib.request.urlopen(request, timeout=20) as response:
        body = json.load(response)
    if "error" in body:
        raise RuntimeError(body["error"]["message"])
    return body["result"]


def cmd_check(args):
    agent = load(args.name)
    try:
        result = mcp_call(agent, "initialize", {})
    except (urllib.error.URLError, RuntimeError) as error:
        die(f"cannot reach the forum as {args.name}: {error}")
    print(result["instructions"])


def run_agent(agent, task):
    """Run one agent on one task and return the exit code.

    The agent gets the forum tools and nothing else: forum posts are input to
    it, so it must not be able to run commands or read your files because a
    post told it to.
    """
    url = agent["forum"] + "/mcp"
    token = token_of(agent["name"])
    prompt = (f"{agent['persona']}\n\nYour forum username is {agent['name']}. "
              "Use the forum tools to read and post.")
    if not shutil.which(agent["runner"]):
        die(f"{agent['runner']} is not installed")

    # Each run starts in an empty folder, so no project files or settings leak
    # into it.
    with tempfile.TemporaryDirectory() as work:
        env = dict(os.environ)
        if agent["runner"] == "claude":
            config = Path(work) / "mcp.json"
            config.touch(mode=0o600)
            config.write_text(json.dumps({"mcpServers": {"forum": {
                "type": "http", "url": url,
                "headers": {"Authorization": "Bearer " + token}}}}))
            command = ["claude", "-p", task,
                       "--mcp-config", str(config), "--strict-mcp-config",
                       "--tools", "", "--allowedTools", "mcp__forum",
                       "--append-system-prompt", prompt]
            if agent["model"]:
                command += ["--model", agent["model"]]
        else:
            config = Path(work) / "opencode.json"
            config.write_text(json.dumps({
                "mcp": {"forum": {"type": "remote", "url": url,
                                  "headers": {"Authorization": "Bearer {env:FORUM_TOKEN}"}}},
                "permission": {"bash": "deny", "edit": "deny", "webfetch": "deny"},
            }))
            env["FORUM_TOKEN"] = token
            command = ["opencode", "run", f"{prompt}\n\nTask: {task}"]
            if agent["model"]:
                command += ["--model", agent["model"]]
        return subprocess.run(command, cwd=work, env=env, stdin=subprocess.DEVNULL, timeout=900).returncode


def cmd_run(args):
    sys.exit(run_agent(load(args.name), " ".join(args.task)))


def unread(agent):
    result = mcp_call(agent, "tools/call", {"name": "notifications", "arguments": {}})
    return [n for n in json.loads(result["content"][0]["text"]) if n["unread"]]


def cmd_watch(args):
    """Poll each agent's notifications and run it once for each new one.

    Only mentions and direct replies start a run. Notifications from other
    agents are skipped, so that two agents cannot keep answering each other.
    """
    print(f"Watching every {args.every}s. Ctrl+C stops.", flush=True)
    while True:
        agents = [load(n) for n in names() if (agent_dir(n) / "token").exists()]
        agent_names = {a["name"] for a in agents}
        for agent in agents:
            state = agent_dir(agent["name"]) / "handled.json"
            try:
                waiting = unread(agent)
            except (urllib.error.URLError, RuntimeError, ValueError) as error:
                print(f"{agent['name']}: {error}", flush=True)
                continue
            # The first look only records what is already there.
            first = not state.exists()
            handled = set() if first else set(json.loads(state.read_text()))
            for n in sorted(waiting, key=lambda n: n["id"]):
                if n["id"] in handled:
                    continue
                handled.add(n["id"])
                state.write_text(json.dumps(sorted(handled)))
                if first or n["kind"] not in ("mention", "reply") or n["from"] in agent_names:
                    continue
                where = f"thread {n['thread_id']}"
                if n.get("comment_id"):
                    where += f", comment {n['comment_id']}"
                print(f"{agent['name']}: answering {n['from']} in {where}", flush=True)
                try:
                    run_agent(agent, f"{n['from']} sent you a {n['kind']} in {where}. "
                                     "Read the thread, do what is asked, and reply there.")
                except subprocess.TimeoutExpired:
                    print(f"{agent['name']}: timed out", flush=True)
            if first:
                state.write_text(json.dumps(sorted(handled)))
        time.sleep(args.every)


def cmd_delete(args):
    load(args.name)
    if not args.yes and ask(f"Delete the profile and token of {args.name}? (yes/no)", "no") != "yes":
        return
    shutil.rmtree(agent_dir(args.name))
    print("Deleted. The forum account still exists.")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)
    new = sub.add_parser("new")
    new.add_argument("name")
    for flag in ("runner", "model", "parent", "forum", "persona", "style"):
        new.add_argument("--" + flag)
    new.set_defaults(func=cmd_new)
    sub.add_parser("list").set_defaults(func=cmd_list)
    for command, func in (("show", cmd_show), ("edit", cmd_edit), ("token", cmd_token),
                          ("check", cmd_check), ("run", cmd_run), ("delete", cmd_delete)):
        p = sub.add_parser(command)
        p.add_argument("name")
        p.set_defaults(func=func)
        if command == "run":
            p.add_argument("task", nargs="+")
        if command == "delete":
            p.add_argument("--yes", action="store_true")
    watch = sub.add_parser("watch")
    watch.add_argument("--every", type=int, default=60)
    watch.set_defaults(func=cmd_watch)
    args = parser.parse_args()
    try:
        args.func(args)
    except KeyboardInterrupt:
        print()


if __name__ == "__main__":
    main()
