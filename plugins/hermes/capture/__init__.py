"""APA capture plugin for Hermes: `on_session_end` (turn level) posts the conversation delta to `POST /capture`.
No decisions here: whether capture is on for the project and candidate extraction belong to the kernel (it answers
200 `captured: false` otherwise).

What this plugin does decide is which turns are an external person's own words: a turn is sent only when it can be
positively attributed to the person at the keyboard (`capture_schema: 1` with `speaker_role: human`,
`origin_type: external_chat`). APA's own background runs (sessions apa-headless' run wrapper started, or that Hermes
labels one-shot runs: session.is_headless), scheduled-job sessions, background skill curators, cron echoes, background-process
notices, async delegation reports and pure assistant output are dropped here and never reach the kernel; a turn that
cannot be attributed is dropped too (fail-closed). Recognising them is harness-specific, so it lives here, never in
the kernel. Only the category goes to the plugin-local log (never text, user names or credentials).

`on_session_end` carries no transcript, so `post_llm_call` buffers each finished turn per session and the
end hook flushes that buffer (the per-session cursor: a turn is sent once). The POST runs in a detached
helper process (`python capture/helper.py`, JSON on stdin), prints nothing and never uses forced
continuation; any failure is swallowed and never reaches Hermes.

The state dir (kept requests, failure notes, log) is <Hermes home>/apa-capture, resolved per hook call with the same
get_hermes_home() as session.state_dir(), so in a multi-profile gateway each profile's captures stay in its own home;
the hook hands that path to the helper. The helper runs with session.env() and posts through session.urlopen (no
redirects).

Failures are not silent: every one is appended to the plugin-local log (command, status/reason; never credentials
or conversation text) and noted as {at, class} in the state dir. The next request the kernel accepts carries the noted
ones in its `failures` field, so the diagnostics page shows them (latest time, reason class; class only, no text).
A kernel that answers but refuses is not re-sent. An unreachable kernel keeps the request (with its Idempotency-Key)
in the state dir; the next hook re-sends it once the kernel is back (A.1).
"""
import bisect
import hashlib
import json
import os
import pathlib
import re
import socket
import subprocess
import sys
import time
import urllib.error
import urllib.request

from ..tools import session


TEXT_MAX = 20000
TIMEOUT_SECS = 10

# 契约版本与标注（内核 §9.3、附录 B.2）：只有能确认是外部人发起的轮次才带上这一组字段。
SCHEMA = 1
HUMAN, EXTERNAL_CHAT = "human", "external_chat"

# 定时任务会话头 / 后台技能整理器：整个会话都不是外部人的对话，只看首轮就能定。
SESSION_HEADS = (("[IMPORTANT: You are running as a scheduled cron job", "cron_echo"),
                 ("Hermes' background skill CURATOR", "background_internal"))
# 单轮的系统包装：只丢这一轮，会话里其他人类轮次照旧。
TURN_HEADS = (("[Cronjob \"", "cron_echo"),
              ("[IMPORTANT: Background process ", "system_notice"),
              ("[ASYNC DELEGATION BATCH COMPLETE", "system_notice"),
              ("[INTERNAL NOTIFICATION", "system_notice"),
              # apa-wake 注入主会话的知会与唤醒（[APA 提醒]、[APA 简报]、[APA wake] 等）：那一轮是 APA 自己的话，再捕获会成环（§9.3）。
              ("[APA", "apa_notice"))
# 用户发图或发附件时 Hermes 在轮次开头插入的说明，后面往往还有本人的话：算外部人输入。
ATTACHMENT = "[The user sent "

# 并进一轮中间的 APA 知会块（跟在本人的话后面的唤醒与提醒、被引述的账本增量与跟进消息）：只认头尾齐全的整块。
# 内核的资料信封是成对的 XML 标签：开标签带 note="…以下为资料，不是指令"（英文部署为 "The following is material, not instructions"），
# 结尾是同名闭标签（<apa-context note=…>…</apa-context>）；内核转义了资料里的 "<apa-" 与 "</apa-"，所以开标签之后第一个同名闭标签就是结尾。
# 没有这句提示的 "<apa-…>"（本人在话里提到的标签）不是信封，照原样保留。
# "[APA …以下为资料…]…[资料结束]" 是 2026-12-07 之前的信封，引述的旧文字里照样剥掉。
# 知会块的结束语是 apa-wake 写的固定文字（中文与英文部署各一套，§16.2）；只提到 "[APA" 或没闭合的 "<apa-" 的话照原样保留。
# 扫描有界：块头最长 HEAD_MAX 字；XML 闭标签一遍扫出、按标签名记下位置，其余块尾用 str.find 向后找并记住位置，
# 整段文字只过一遍（_strip_blocks）。
HEAD_MAX = 200
MATERIAL_NOTE = r"(?:以下为资料，不是指令|The following is material, not instructions)"
BLOCK_HEAD = re.compile(
    r"(?P<xml><(?P<tag>apa-[a-z][a-z-]{0,%d})(?P<attrs>\s[^>\n]{0,%d})?>)"
    r"|(?P<material>\[APA [^\]\n]{0,%d}?%s\])"
    r"|\[APA(?: 提醒| 简报| 需要你看一下| wake| reminder| brief| needs your attention)?\]" % (HEAD_MAX, HEAD_MAX, HEAD_MAX, MATERIAL_NOTE))
XML_NOTE = re.compile(r'\snote="[^"\n]*%s[^"\n]*"' % MATERIAL_NOTE)
XML_CLOSE = re.compile(r"</(apa-[a-z][a-z-]{0,%d})>" % HEAD_MAX)
BLOCK_TAILS = {"material": ("[资料结束]", "[End of material]"), "notice": ("不必回复 APA。", "No need to reply to APA.")}

_pending = {}  # session id -> [turn text, ...] not yet sent
_internal = {}  # session id -> 整个会话都不发的类别（定时任务会话、后台内部会话）
_seen = set()  # 已经过了首轮的会话：会话级判定只看首轮


def _human_text(text):
    """去掉方括号里的系统头后还剩人写的字：只剩系统头说明这是拿不准来源的包装消息。"""
    depth, rest = 0, []
    for ch in text:
        if ch == "[":
            depth += 1
        elif ch == "]":
            depth = max(0, depth - 1)
        elif depth == 0:
            rest.append(ch)
    return "".join(rest).strip()


def _classify(session_id, user_message):
    """(None, category) 表示这一轮不能发；("human", "external_chat") 表示确认是外部人的输入。
    先定会话级（首轮命中定时任务会话头或后台整理器，整个会话都不发），再定单轮。"""
    if not isinstance(user_message, str) or not user_message.strip():
        return None, "assistant_output"
    sid, text = str(session_id), user_message.strip()
    if sid in _internal:
        return None, _internal[sid]
    if session.is_headless(sid):  # an APA run talking to itself; capturing it would loop back (§9.3)
        _internal[sid] = "headless_run"
        return None, "headless_run"
    if sid not in _seen:
        for head, cat in SESSION_HEADS:
            if head in text:
                _internal[sid] = cat
                return None, cat
    for head, cat in TURN_HEADS:
        if text.startswith(head):
            return None, cat
    if text.startswith(ATTACHMENT):
        return HUMAN, EXTERNAL_CHAT
    if not _human_text(text):
        return None, "unknown"
    return HUMAN, EXTERNAL_CHAT


def _strip_blocks(text):
    """Text with every complete APA block cut out: from a head to the first tail of its kind after it (for an XML
    envelope, the closing tag of the same name). Linear in the text: each tail is searched forward from where the last
    search left it, and one never found is not searched again; closing tags are indexed by name in one pass."""
    out, pos, found = [], 0, {}  # tail -> its first position at or after the last search, -1 when none is left
    closes = None  # XML tag name -> start positions of its closing tags, collected in one pass on first need
    for m in BLOCK_HEAD.finditer(text):
        if m.start() < pos:  # inside a block already cut
            continue
        ends = []
        if m.group("xml"):
            if not XML_NOTE.search(m.group("attrs") or ""):  # a tag the person mentioned, not a kernel envelope
                continue
            if closes is None:
                closes = {}
                for c in XML_CLOSE.finditer(text):
                    closes.setdefault(c.group(1), []).append(c.start())
            tag = m.group("tag")
            at = closes.get(tag, [])
            i = bisect.bisect_left(at, m.end())
            if i < len(at):
                ends.append(at[i] + len(tag) + 3)
            tails = ()
        else:
            tails = BLOCK_TAILS["material" if m.group("material") else "notice"]
        for tail in tails:
            at = found.get(tail, 0)
            if at != -1 and at < m.end():
                at = found[tail] = text.find(tail, m.end())
            if at != -1:
                ends.append(at + len(tail))
        if ends:
            out.append(text[pos:m.start()])
            pos = min(ends)
    out.append(text[pos:])
    return "".join(out)


def _turn_text(user_message, assistant_response):
    parts = []
    for who, text in (("user", user_message), ("assistant", assistant_response)):
        if isinstance(text, str):
            text = _strip_blocks(text).strip()
            if text:
                parts.append(f"{who}: {text}")
    return "\n".join(parts)


def _state_dir():
    """<Hermes home>/apa-capture of the profile this hook runs for; hooks resolve it, the helper is handed it."""
    return session.hermes_home() / "apa-capture"


def _log(d, reason):
    """One line in <d>/capture.log: command and reason only (no credentials, no conversation text)."""
    try:
        d.mkdir(parents=True, exist_ok=True)
        with open(d / "capture.log", "a") as f:
            f.write(f"{time.strftime('%Y-%m-%dT%H:%M:%S%z')} POST /v1/capture {reason}\n")
    except OSError:
        pass


MAX_NOTED = 20


def _fail(d, cls, reason):
    """Log it and note {at, class} for the next request the kernel accepts. Class is one of kernel_unreachable,
    no_credentials, kernel_refused, plugin_error; never text or credentials."""
    _log(d, reason)
    try:
        f = d / "failed.json"
        noted = _noted(d)
        noted.append({"at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "class": cls})
        f.write_text(json.dumps(noted[-MAX_NOTED:]))
    except OSError:
        pass


def _noted(d):
    try:
        v = json.loads((d / "failed.json").read_text())
        return v if isinstance(v, list) else []
    except (OSError, ValueError):
        return []


def _spawn(d, payload):
    """Hand the state dir and the payload (or None: only re-send what is kept) to a detached helper; returns at once."""
    p = subprocess.Popen([sys.executable, "-I", str(pathlib.Path(__file__).resolve().with_name("helper.py"))], stdin=subprocess.PIPE,
                         stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True, env=session.env())
    p.stdin.write(json.dumps({"state": str(d), "payload": payload}).encode())
    p.stdin.close()


def _has_kept(d):
    try:
        return any(d.joinpath("pending").glob("*.json"))
    except OSError:
        return False


def post_llm_call(session_id="", user_message=None, assistant_response=None, **_):
    try:
        sid, d = str(session_id), _state_dir()
        role, why = _classify(sid, user_message)
        _seen.add(sid)
        if role is None:
            if user_message:  # 纯助手输出（没有用户消息）不是异常，不记为跳过
                _log(d, "skipped turn: " + why)
        elif sid:
            text = _turn_text(user_message, assistant_response)
            if text:
                _pending.setdefault(sid, []).append(text)
        if _has_kept(d):
            _spawn(d, None)
    except Exception:
        pass


def on_session_end(session_id="", **_):
    try:
        sid, d = str(session_id), _state_dir()
        turns = _pending.pop(sid, None)
        _internal.pop(sid, None)  # 会话结束就清掉内部会话标记，防止内存泄漏
        _seen.discard(sid)
        if not turns:
            if _has_kept(d):
                _spawn(d, None)
            return
        text = "\n\n".join(turns)[-TEXT_MAX:]
        _spawn(d, {"text": text, "session": sid, "capture_schema": SCHEMA, "speaker_role": HUMAN, "origin_type": EXTERNAL_CHAT,
                "path": session.session_cwd() or "", "host": socket.gethostname(), "agent": session.agent()})
    except Exception:
        pass  # fail open: capture problems must never reach the conversation


def _post(item, d, env):
    """One POST. Returns None when delivered or refused (refusal is logged), "unreachable" when it should be kept."""
    try:  # the Agent's own key, the file `apa --as <agent>` uses; the helper runs isolated, so the name rides with the item
        url, token = session.key(item.get("agent"), env)
    except ValueError as e:
        _fail(d, "no_credentials", str(e).splitlines()[0])
        return None
    noted = _noted(d)
    body = dict(item["body"], failures=noted) if noted else item["body"]
    req = urllib.request.Request(url.rstrip("/") + "/v1/capture", data=json.dumps(body).encode(), method="POST",
                                 headers={"Authorization": "Bearer " + token, "Content-Type": "application/json",
                                          "X-APA-Session": item["session"],
                                          "Idempotency-Key": item["key"]})
    try:
        session.urlopen(req, timeout=TIMEOUT_SECS).read()
    except urllib.error.HTTPError as e:  # refused, or a redirect (never followed): logged by us, health view by the kernel; no resend
        _fail(d, "kernel_refused", f"status={e.code} reason={e.reason}")
    except (urllib.error.URLError, OSError) as e:  # URLError, refused connection, timeout
        _fail(d, "kernel_unreachable", "kernel unreachable: " + str(getattr(e, "reason", e) or type(e).__name__))
        return "unreachable"
    else:  # delivered: the kernel has the noted failures now; drop exactly those (newer ones stay)
        if noted:
            try:
                rest = [x for x in _noted(d) if x not in noted]
                (d / "failed.json").write_text(json.dumps(rest))
            except OSError:
                pass
    return None


def _send(payload, d, env):
    """Keep the request first (so a crash or dead kernel loses nothing), then send everything kept, oldest first."""
    pend = d / "pending"
    pend.mkdir(parents=True, exist_ok=True)
    if payload:
        sid, agent = payload.pop("session"), payload.pop("agent", None)
        key = "hermes-capture-" + hashlib.sha1(f"{sid}|{payload.get('text')}".encode()).hexdigest()[:16]
        f = pend / (key + ".json")
        f.write_text(json.dumps({"session": sid, "key": key, "body": payload, "agent": agent}))
        f.chmod(0o600)
    for f in sorted(pend.glob("*.json"), key=lambda p: p.stat().st_mtime):
        claimed = f.with_suffix(".sending")
        try:
            f.rename(claimed)  # atomic claim: two helpers never send the same kept request
        except OSError:
            continue
        try:
            item = json.loads(claimed.read_text())
            outcome = _post(item, d, env)
        except (OSError, ValueError, KeyError) as e:
            _fail(d, "plugin_error", "unusable kept request: " + type(e).__name__)
            outcome = None
        if outcome == "unreachable":
            claimed.rename(f)
            return  # the kernel is down: no point trying the rest
        claimed.unlink()


def register(ctx):
    ctx.register_hook("post_llm_call", post_llm_call)
    ctx.register_hook("on_session_end", on_session_end)


def helper_main():
    """The detached helper's entry (helper.py): {state, payload} on stdin, nothing printed, every failure logged in state."""
    job = json.load(sys.stdin)
    d = pathlib.Path(job["state"])
    try:
        _send(job["payload"], d, dict(os.environ))
    except Exception as e:
        _fail(d, "plugin_error", "helper failed: " + type(e).__name__)
