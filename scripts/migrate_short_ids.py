"""Create a migrated pair of SQLite databases. The source is always opened read-only.

Usage: python3 scripts/migrate_short_ids.py data /path/to/new-directory
For final cutover copy a quiescent source. This program never replaces a service DB.
"""

import argparse
import collections
import contextlib
import hashlib
import json
import os
import re
import sqlite3
import tempfile
from pathlib import Path

# Index real local identities before changing any references. Tool and message hashes
# share a base when one call sent several bubbles. Their suffixes identify the bubbles.
TABLES = (
    "members",
    "conversations",
    "messages",
    "work",
    "artifacts",
    "memories",
    "responsibilities",
    "tool_runs",
    "action_checkpoints",
)
KINDS = "member|room|msg|work|artifact|memory|responsibility|tool"
LONG = re.compile(rf"({KINDS})_([0-9a-f]{{64}}|[0-9a-f]{{24}})(_[0-9]+)?")
TOKEN = re.compile(
    rf"(?:(?<![A-Za-z0-9_])|(?<=\\[nrt])|(?<=legacy_))(?:(?:status_|coordination_|continuation_)*"
    rf"(?:{KINDS})_(?:[a-f0-9]{{64}}|[a-f0-9]{{24}})(?:_[0-9]+)?"
    r"|budget_room_[0-9a-f]{24}[0-9]{4}-[0-9]{2}-[0-9]{2})(?![A-Za-z0-9_])"
)
COMPOSITE = re.compile(r"(?:status_|coordination_|continuation_|budget_)+")
CALL_FIELD = re.compile(r'"(?:call_id|tool_call_id|id)"\s*:\s*"([^"\\]+)"')


def plan_ids(db):
    ids = {
        row[0]
        for table in TABLES
        for row in db.execute(f"SELECT DISTINCT id FROM {table}")
    }
    # A pending send reserves its prospective first bubble before that bubble exists.
    # Reserve the base together with the tool ID, but never translate a nonexistent
    # source mentioned in a notebook into a real message.
    future_messages = {
        "msg_" + run[5:]
        for (run,) in db.execute(
            "SELECT id FROM tool_runs WHERE name IN ('send_message','ask_question') AND id LIKE 'tool_%'"
        )
    }
    # Include bases that are only reachable through a derived work/status identifier.
    for old in tuple(ids):
        inner = COMPOSITE.sub("", old, count=1)
        if old.startswith("budget_room_"):
            inner = old[7:-10]
        if inner != old and LONG.fullmatch(inner):
            ids.add(inner)
    occupied = {x for x in ids if not LONG.fullmatch(x)}
    groups = collections.defaultdict(list)
    for old in sorted(ids | future_messages):
        match = LONG.fullmatch(old)
        if match:
            kind, digits, suffix = match.groups()
            groups[digits].append((old, kind, suffix or ""))
    mapping = {}
    for digits, records in sorted(groups.items()):
        for length in range(16, len(digits) + 1, 4):
            new = {
                old: f"{kind}_{digits[:length]}{suffix}"
                for old, kind, suffix in records
            }
            if occupied.isdisjoint(new.values()):
                mapping.update(new)
                occupied.update(new.values())
                break
        else:
            raise ValueError("无法给已有记录分配唯一短号")
    for old in ids:
        prefix = COMPOSITE.match(old)
        if prefix:
            end = -10 if old.startswith("budget_room_") else len(old)
            inner = old[prefix.end() : end]
            if inner in mapping:
                mapping[old] = prefix.group() + mapping[inner] + old[end:]
    if len(mapping.values()) != len(set(mapping.values())):
        raise ValueError("派生编号发生冲突")
    return {old: new for old, new in mapping.items() if old in ids}


def old_tool_id(identity):
    return "tool_" + hashlib.sha256("\0".join(identity).encode()).hexdigest()


def bind_calls(db, obs):
    """Recover only verifiable origins. A receipt or an exact SHA-256 match is evidence."""
    runs = {
        r[0]: r[1:] for r in db.execute("SELECT id,work_id,member_id FROM tool_runs")
    }
    owners = collections.defaultdict(set)
    for work, member in runs.values():
        owners[work].add(member)
    bindings = {}
    checked = set()
    observed_ids = set()

    def bind(run, origin):
        if not origin:
            return
        prior = bindings.setdefault(run, origin)
        if prior != origin:
            raise ValueError(f"工具调用来源不一致 {run}")

    def verify(work, member, call):
        observed_ids.add(call)
        key = (work, member, call)
        if not call or key in checked:
            return
        checked.add(key)
        run = old_tool_id(key)
        if runs.get(run) == (work, member):
            bind(run, call)

    for table in ("action_checkpoints", "working_contexts"):
        work_column = "work_id" if table == "action_checkpoints" else "''"
        for work, member, raw in db.execute(
            f"SELECT {work_column},member_id,messages FROM {table}"
        ):
            for item in json.loads(raw):
                for call in item.get("tool_calls", []):
                    verify(work, member, call["id"])
                if item.get("role") == "tool" and item.get("tool_call_id"):
                    try:
                        receipt = json.loads(item.get("content", ""))
                    except ValueError:
                        continue
                    run = (
                        receipt.get("tool_run_id")
                        if isinstance(receipt, dict)
                        else None
                    )
                    if run in runs and runs[run][1] == member:
                        # Migrated windows may contain rereads. Accept a receipt only for
                        # its actual call, checked against the stored deterministic ID.
                        if len(run) == 69:
                            verify(*runs[run], item["tool_call_id"])
                        elif work and runs[run] == (work, member):
                            bind(run, item["tool_call_id"])
    # Observations include raw WebSocket frames and JSON embedded as strings. Only an
    # exact digest of the original identities can bind a candidate from these bytes.
    for (
        work,
        inp,
        out,
    ) in obs.execute("""SELECT r.work_id,x.input,x.output FROM snapshots x
            JOIN steps s ON s.id=x.step_id JOIN runs r ON r.id=s.run_id
            WHERE s.kind IN ('model','request','steering','compact')"""):
        if work not in owners:
            continue
        for raw in (inp, out):
            for call in set(CALL_FIELD.findall(raw.replace('\\"', '"'))):
                for member in owners[work]:
                    verify(work, member, call)
    # An earlier call may survive only inside a different subsequent action's history.
    # Verify those candidates against the original digest as well.
    remaining = collections.defaultdict(set)
    for run, owner in runs.items():
        if len(run) == 69 and run not in bindings:
            remaining[owner].add(run)
    for (work, member), targets in remaining.items():
        prefix = hashlib.sha256((work + "\0" + member + "\0").encode())
        for call in observed_ids:
            if not call:
                continue
            candidate = prefix.copy()
            candidate.update(call.encode())
            run = "tool_" + candidate.hexdigest()
            if run in targets:
                bind(run, call)
    return bindings


def rewrite_tables(db, tables, convert):
    for table, columns in tables.items():
        if not columns:
            continue
        names = ",".join(columns)
        assignments = ",".join(c + "=?" for c in columns)
        # rowid is preserved, including message order and SQLite pagination cursors.
        for row in db.execute(f"SELECT rowid,{names} FROM {table} ORDER BY rowid"):
            values = [convert(table, c, v, row[0]) for c, v in zip(columns, row[1:])]
            if values != list(row[1:]):
                db.execute(
                    f"UPDATE {table} SET {assignments} WHERE rowid=?", [*values, row[0]]
                )


def migrate(db, obs, output):
    if db.execute(
        "SELECT count(*) FROM pragma_table_info('tool_runs') WHERE name='call_id'"
    ).fetchone()[0]:
        return {"already_migrated": True}
    mapping = plan_ids(db)
    bindings = bind_calls(db, obs)
    # Unresolved tokens in role-written notes must remain visible as such. Never bind
    # a misspelling to another source by prefix or semantic similarity.
    unresolved_notes = set()
    signed_turns = collections.Counter()

    def replace(text):
        def source(match):
            key = match.group()
            return mapping.get(key, key)

        return TOKEN.sub(source, text)

    def history(raw, table):
        messages = json.loads(raw)
        for msg in messages:
            if "content" in msg:
                msg["content"] = replace(msg["content"])
            for call in msg.get("tool_calls", []):
                call["function"]["arguments"] = replace(call["function"]["arguments"])
            native = msg.get("response_items", [])
            signed = any(
                "thoughtSignature" in part
                for item in native
                for part in item.get("parts", [])
            )
            before = json.dumps(native, ensure_ascii=False) if signed else None
            for item in native:
                # Provider IDs, encrypted state and thought signatures are opaque.
                # Translate only the application payloads that the model will read.
                if item.get("type") == "function_call":
                    item["arguments"] = replace(item["arguments"])
                elif item.get("type") == "function_call_output" and isinstance(
                    item.get("output"), str
                ):
                    item["output"] = replace(item["output"])
                for part in (
                    item.get("content", [])
                    if isinstance(item.get("content"), list)
                    else []
                ):
                    if isinstance(part, dict) and isinstance(part.get("text"), str):
                        part["text"] = replace(part["text"])
                if isinstance(item.get("content"), str):
                    item["content"] = replace(item["content"])
                for part in item.get("parts", []):
                    if "text" in part:
                        part["text"] = replace(part["text"])
                    if "functionCall" in part and "args" in part["functionCall"]:
                        f = part["functionCall"]
                        f["args"] = json.loads(
                            replace(json.dumps(f["args"], ensure_ascii=False))
                        )
            if signed and json.dumps(native, ensure_ascii=False) != before:
                # The signature covers the historical vendor turn. Both adapters already
                # support replaying visible text/calls/receipts without a native item.
                # Preserve the actual provider identity and never submit an edited signature.
                del msg["response_items"]
                signed_turns[table] += 1
        return json.dumps(messages, ensure_ascii=False, separators=(",", ":"))

    run_names = dict(db.execute("SELECT rowid,name FROM tool_runs"))

    def convert(table, col, value, rowid):
        if not isinstance(value, str):
            return value
        if (
            table == "tool_runs"
            and col == "result"
            and run_names[rowid] in ("search", "read_page")
        ):
            return value  # original external response
        if (
            table == "tool_runs"
            and col == "arguments"
            and run_names[rowid] == "organize_context"
        ):
            note = json.loads(value).get("note", "")
            for ref in re.findall(
                rf"(?<![A-Za-z0-9_])(?:{KINDS})_[0-9a-f]{{17,}}(?:_[0-9]+)?", note
            ):
                if ref not in mapping:
                    unresolved_notes.add(ref)
        if table in ("action_checkpoints", "working_contexts") and col == "messages":
            return history(value, table)
        if col == "call_id":
            return value
        return replace(value)

    # Check the exact actions that may be resumed. The final assistant batch can
    # contain both completed and not-yet-executed calls; preserve that distinction.
    recoveries = []
    for work, member, raw in db.execute("""SELECT a.work_id,a.member_id,a.messages
            FROM action_checkpoints a JOIN work w ON w.id=a.work_id
            WHERE w.status IN ('failed','running','pending','paused','waiting_budget')"""):
        for message in json.loads(raw):
            for call in message.get("tool_calls", []):
                origin = call["id"]
                run = old_tool_id((work, member, origin))
                old = db.execute(
                    "SELECT id,status FROM tool_runs WHERE id=?", (run,)
                ).fetchone()
                recoveries.append(
                    (mapping.get(work, work), mapping.get(member, member), origin, old)
                )
    db.execute("BEGIN")
    obs.execute("BEGIN")
    db.execute("PRAGMA defer_foreign_keys=ON")
    if not db.execute(
        "SELECT count(*) FROM pragma_table_info('tool_runs') WHERE name='call_id'"
    ).fetchone()[0]:
        db.execute("ALTER TABLE tool_runs ADD COLUMN call_id TEXT NOT NULL DEFAULT ''")
    db.executemany(
        "UPDATE tool_runs SET call_id=? WHERE id=?",
        ((call, run) for run, call in bindings.items()),
    )
    db.execute(
        "CREATE UNIQUE INDEX IF NOT EXISTS tool_origin ON tool_runs(work_id,member_id,call_id) WHERE call_id<>''"
    )
    tables = {
        t: [
            r[1]
            for r in db.execute(f"PRAGMA table_info({t})")
            if r[2].upper() == "TEXT"
        ]
        for (t,) in db.execute(
            "SELECT name FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%'"
        )
    }
    rewrite_tables(db, tables, convert)
    # The trace IDs and raw model snapshots describe the original event. Only the
    # fields linking an execution to a business record need the new identities.
    rewrite_tables(
        obs,
        {
            "runs": [
                "work_id",
                "parent_work_id",
                "member_id",
                "conversation_id",
                "source_id",
                "root_id",
            ],
            "steps": [
                "business_id",
                "member_id",
                "conversation_id",
                "target_conversation_id",
                "name",
            ],
        },
        convert,
    )

    verified_origins = {(mapping.get(run, run), call) for run, call in bindings.items()}
    recovered = 0
    for work, member, origin, old in recoveries:
        new = db.execute(
            "SELECT id,status FROM tool_runs WHERE work_id=? AND member_id=? AND call_id=? AND call_id<>''",
            (work, member, origin),
        ).fetchone()
        if old and new != (mapping.get(old[0], old[0]), old[1]):
            raise ValueError(f"断点找不到先前已执行的记录 {old[0]}")
        if new and not old and (new[0], origin) not in verified_origins:
            raise ValueError(f"断点错误匹配到其他调用 {new[0]}")
        recovered += bool(new)
    for connection in (db, obs):
        if connection.execute("PRAGMA foreign_key_check").fetchone():
            raise ValueError("迁移后存在失效外键")
        if connection.execute("PRAGMA integrity_check").fetchone() != ("ok",):
            raise ValueError("迁移后 SQLite 完整性校验失败")
        connection.commit()
    write_browser_migration(output, mapping)
    return {
        "converted_ids": len(mapping),
        "signed_turns_rebuilt": dict(signed_turns),
        "verified_tool_calls": len(bindings),
        "checkpoint_call_entries": len(recoveries),
        "checkpoint_matching_receipts": recovered,
        "unresolved_note_references": sorted(unresolved_notes),
    }


def write_browser_migration(output, mapping):
    # The web UI keeps three preferences outside SQLite. This one-time local script
    # can carry them over at deployment without adding any alias lookup to the API.
    client = {
        k: v
        for k, v in mapping.items()
        if k.startswith(("room_", "work_", "coordination_", "continuation_"))
    }
    script = """// 仅在正式切换时，在原 Drop By 页面执行一次以保留当前房间和已读位置。
(() => {
  const ids = __MAPPING__;
  const room = localStorage.getItem('dropby-room');
  const seen = JSON.parse(localStorage.getItem('dropby-seen') || '{}');
  const notices = JSON.parse(localStorage.getItem('dropby-read-reply-notices') || '[]');
  const positions = {};
  for (const [id, seq] of Object.entries(seen)) {
    const key = ids[id] || id;
    positions[key] = Math.max(positions[key] || 0, seq);
  }
  if (room && ids[room]) localStorage.setItem('dropby-room', ids[room]);
  localStorage.setItem('dropby-seen', JSON.stringify(positions));
  localStorage.setItem('dropby-read-reply-notices', JSON.stringify([...new Set(notices.map(id => ids[id] || id))]));
})();
"""
    (output / "browser-storage.js").write_text(
        script.replace("__MAPPING__", json.dumps(client, separators=(",", ":")))
    )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("source", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument(
        "--offline",
        action="store_true",
        help="源库已停写且 WAL 已合并时，读取无配套文件的 SQLite 快照",
    )
    args = parser.parse_args()
    output = args.output.resolve()
    if output.exists():
        parser.error("输出目录已存在，请指定一个新的副本目录")
    output.parent.mkdir(parents=True, exist_ok=True)
    # Build the pair in a private staging directory and publish only on success.
    with tempfile.TemporaryDirectory(dir=output.parent) as tmp:
        stage = Path(tmp) / "data"
        stage.mkdir(mode=0o700)
        with contextlib.ExitStack() as stack:
            copies = []
            sources = []
            for name in ("dropby.sqlite", "observe.sqlite"):
                path = (args.source / name).resolve()
                uri = path.as_uri() + "?mode=ro"
                if args.offline:
                    wal = Path(str(path) + "-wal")
                    if wal.exists() and wal.stat().st_size:
                        parser.error(
                            "源库仍有 WAL，请使用普通只读快照模式以纳入这些记录"
                        )
                    uri += "&immutable=1"
                src = stack.enter_context(
                    contextlib.closing(sqlite3.connect(uri, uri=True))
                )
                src.execute("BEGIN")
                src.execute("SELECT count(*) FROM sqlite_schema").fetchone()
                dst = stack.enter_context(
                    contextlib.closing(sqlite3.connect(stage / name))
                )
                os.chmod(stage / name, 0o600)
                sources.append(src)
                copies.append(dst)
            for src, dst in zip(sources, copies):
                src.backup(dst)
                src.rollback()
                dst.execute("PRAGMA foreign_keys=ON")
            report = migrate(*copies, stage)
            # A closed portable copy should also open read-only on SQLite builds
            # that cannot create WAL sidecars with mode=ro. Services enable WAL on open.
            for dst in copies:
                dst.execute("PRAGMA journal_mode=DELETE")
        stage.rename(output)
    print(json.dumps(report, ensure_ascii=False, indent=2))


if __name__ == "__main__":
    main()
