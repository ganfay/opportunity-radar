#!/usr/bin/env python3
"""Hourly, without a laptop: collect (code) -> cards (AI) -> digest (code). Started by radar-ai.timer.

The AI sees only the radar's MCP tools. Its result is checked by counting what is still unprocessed,
not by its own words. If it fails, the digest still goes out and says so."""
import fcntl, json, os, re, subprocess, sys

HERE = os.path.dirname(os.path.dirname(os.path.realpath(__file__)))  # deploy/server
AI_NAME = "radar-ai"


def gate(command, text="", timeout=300):
    """The same commands, with the same rules, as the laptop's key."""
    p = subprocess.run([os.path.join(HERE, "ssh-gate.sh")], input=text, text=True, capture_output=True,
                       timeout=timeout, env={**os.environ, "SSH_ORIGINAL_COMMAND": command})
    return p.returncode, p.stdout, p.stderr


def state():
    """digest due?, posts and cards that still wait for the AI"""
    tools = [("digest_status", {}), ("pending_items", {"limit": 1}), ("cards_without_facts", {"limit": 1})]
    msgs = [{"id": 0, "method": "initialize", "params": {"protocolVersion": "2025-06-18", "capabilities": {},
             "clientInfo": {"name": "run.py", "version": "1"}}}, {"method": "notifications/initialized"}]
    msgs += [{"id": i, "method": "tools/call", "params": {"name": n, "arguments": a}} for i, (n, a) in enumerate(tools, 1)]
    _, out, err = gate("mcp", "".join(json.dumps({"jsonrpc": "2.0", **m}) + "\n" for m in msgs), 60)
    got = {}
    for line in out.splitlines():
        m = json.loads(line)
        if m.get("id"):
            got[m["id"]] = json.loads(m["result"]["content"][0]["text"])
    if len(got) != 3:
        raise RuntimeError(f"radar mcp: {err.strip()[-200:]}")
    return got[1]["due"], got[2]["remaining_total"], got[3]["remaining_total"]


def ask_ai():
    """returns (note, error)"""
    cmd = ["docker", "compose", "run", "--rm", "-T", "--name", AI_NAME, AI_NAME, "run"]
    try:
        p = subprocess.run(cmd, cwd=HERE, stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=720)
    except subprocess.TimeoutExpired:
        subprocess.run(["docker", "rm", "-f", AI_NAME], capture_output=True)
        return "", "не вклався в 12 хвилин"
    print("ai: exit", p.returncode, p.stderr.strip()[-600:])
    try:
        r = json.loads(p.stdout)
    except ValueError:
        return "", (p.stderr.strip().splitlines() or ["немає відповіді"])[-1][:200]
    print("ai:", r.get("status"), "tokens", (r.get("usage") or {}).get("total_tokens"), "denied", r.get("denied_actions"))
    if p.returncode or r.get("status") != "SUCCESS":
        return "", str(r.get("error") or r.get("status"))[:200]
    m = re.search(r"<note>(.*?)</note>", r.get("response") or "", re.S)
    return (m[1].strip()[:1500] if m else ""), ""


def main():
    lock = open(os.path.join(os.environ.get("XDG_RUNTIME_DIR", "/tmp"), "radar-ai.lock"), "w")
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        print("already running")
        return 0
    alerts = []
    code, out, err = gate("collect all")
    lines = (out + err).strip().splitlines()
    print("\n".join(l for l in lines if " run #" in l or l.startswith(("ALERT", "error"))))
    if code:
        found = [l for l in lines if l.startswith("ALERT:")] or lines[-1:]
        alerts += ["⚠️ " + l[:200] for l in found[:5]]
    due, posts, cards = state()
    print(f"digest due: {due}, posts waiting: {posts}, cards without facts: {cards}")
    note, failed = "", False
    if due or posts or cards:
        note, error = ask_ai()
        _, posts, cards = state()
        failed = bool(error or posts)
        if failed:
            alerts.append(f"⚠️ ШІ на сервері: {error or 'розібрав не все'}. Чекають постів: {posts}")
            print(alerts[-1])
    if due:
        code, out, err = gate("digest send", "\n".join([note, *alerts]).strip())
        print((out + err).strip()[-600:])
        failed = failed or code != 0
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
