"""Reads of the Hermes session store, the same on both kinds of Hermes this plugin runs on.

Hermes with the storage interface (``persistence_assembly``; its goals module hands out a store handle with
``sessions``, ``messages``, ``lineage``, ``search`` and ``usage_analytics``) is read through that interface. Hermes
before it hands out a ``hermes_state.SessionDB``, which is read as before: its methods and, for what it has no method
for, SQL on its reader connection. :func:`reads` picks by what the handle has, never by version.
"""
from __future__ import annotations

import json
from typing import Any, Iterable, Optional


class Unavailable(Exception):
    """No session store, or one this module cannot read."""


def handle():
    """The process's session store handle from Hermes's goals module; raises :class:`Unavailable`."""
    try:
        from hermes_cli.goals import _get_session_db
        db = _get_session_db()
    except Exception as exc:
        raise Unavailable(str(exc)) from exc
    if db is None:
        raise Unavailable("the Hermes session store is unavailable")
    return db


def reads(db=None) -> "StoreReads | LegacyReads":
    """The reads over ``db`` (default: :func:`handle`)."""
    db = handle() if db is None else db
    if isinstance(db, (StoreReads, LegacyReads)):
        return db
    if callable(getattr(db, "get_session", None)) and hasattr(db, "_read_ctx"):
        return LegacyReads(db)
    if hasattr(db, "sessions") and hasattr(db, "messages") and hasattr(db, "lineage"):
        return StoreReads(db)
    raise Unavailable(f"cannot read a session store of type {type(db).__name__}")


def _meta(raw: Any) -> Optional[dict]:
    if isinstance(raw, str):
        try:
            raw = json.loads(raw)
        except ValueError:
            return None
    return raw if isinstance(raw, dict) else None


def _usage_row(sid, title, source, model, provider, started, last_active, counts, cost) -> dict:
    return {"id": sid, "title": title, "source": source, "model": model, "provider": provider, "started_at": started,
            "last_active": last_active, "input": counts[0], "output": counts[1], "cache_read": counts[2],
            "cache_write": counts[3], "reasoning": counts[4], "calls": counts[5], "cost": cost}


class LegacyReads:
    """Reads over a ``hermes_state.SessionDB``."""

    def __init__(self, db):
        self.db = db

    def get_session(self, session_id: str) -> Optional[dict]:
        return self.db.get_session(session_id)

    def titles(self, session_ids: Iterable[str]) -> dict[str, str]:
        """``{session id: title}`` of the given sessions that exist and have a title, in one read."""
        ids = list(dict.fromkeys(session_ids))
        if not ids:
            return {}
        with self.db._read_ctx() as conn:
            rows = conn.execute(f"SELECT id, title FROM sessions WHERE id IN ({','.join('?' for _ in ids)})",
                                ids).fetchall()
        return {sid: title for sid, title in rows if isinstance(title, str) and title}

    def compression_tip(self, session_id: str) -> str:
        return self.db.get_compression_tip(session_id) or session_id

    def compression_lineage(self, session_id: str) -> list[str]:
        return list(self.db.get_compression_lineage(session_id) or [])

    def latest_messages(self, session_id: str, limit: int) -> list[dict]:
        try:
            return list(self.db.get_messages(session_id, limit=limit, latest=True) or [])
        except TypeError:
            return list(self.db.get_messages(session_id) or [])

    def search_messages(self, query: str, *, exclude_sources: list[str], role_filter: list[str], limit: int) -> list[dict]:
        rows = self.db.search_messages(query, exclude_sources=exclude_sources, role_filter=role_filter, limit=limit)
        return [r for r in rows or [] if isinstance(r, dict)]

    def decode(self, raw: Any) -> Any:
        try:
            return self.db._decode_content(raw) if hasattr(self.db, "_decode_content") else raw
        except Exception:
            return raw

    def message_rows(self, hits: Iterable[dict]) -> list[dict]:
        """``{"id", "display_kind", "display_metadata", "compressed_summary", "content"}`` of the rows ``hits``
        name by ``id``; content decoded, metadata a dict or None."""
        ids = [h["id"] for h in hits if isinstance(h.get("id"), int)]
        if not ids:
            return []
        with self.db._read_ctx() as conn:
            found = conn.execute(
                "SELECT id, display_kind, display_metadata, _compressed_summary, content FROM messages "
                f"WHERE id IN ({','.join('?' for _ in ids)})", ids).fetchall()
        return [{"id": row_id, "display_kind": kind, "display_metadata": _meta(meta), "compressed_summary": bool(summary),
                 "content": self.decode(raw)} for row_id, kind, meta, summary, raw in found]

    def written_calls(self, session_id: str) -> list[tuple[int, float, Any]]:
        """``(row id, timestamp, tool calls)`` of the session's assistant rows that may call write_file or patch,
        every visibility, oldest first; tool calls decoded (None when they do not decode)."""
        with self.db._read_ctx() as conn:
            rows = conn.execute(
                "SELECT id, timestamp, tool_calls FROM messages WHERE session_id = ? AND role = 'assistant' "
                "AND tool_calls IS NOT NULL AND (tool_calls LIKE '%write\\_file%' ESCAPE '\\' "
                "OR tool_calls LIKE '%patch%') ORDER BY id", (session_id,)).fetchall()
        out = []
        for row_id, ts, raw in rows:
            try:
                calls = json.loads(raw)
            except (TypeError, ValueError):
                calls = None
            out.append((row_id, ts, calls))
        return out

    def rewound_rows(self, session_id: str) -> tuple[list[dict], list[int]]:
        """The rows a rewind hid in the session after its newest compaction handoff row, oldest first, as
        ``{"id", "role", "content", "timestamp", "display_kind", "display_metadata"}`` (content decoded), and the
        ids of the live rows after the first of them."""
        with self.db._read_ctx() as conn:
            hidden = conn.execute(
                "SELECT id, role, content, timestamp, display_kind, display_metadata FROM messages "
                "WHERE session_id = ? AND active = 0 AND compacted = 0 "
                "AND id > COALESCE((SELECT MAX(id) FROM messages WHERE session_id = ? AND _compressed_summary = 1), 0) "
                "ORDER BY id", (session_id, session_id)).fetchall()
            live = [r[0] for r in conn.execute(
                "SELECT id FROM messages WHERE session_id = ? AND active = 1 AND id > ? ORDER BY id",
                (session_id, hidden[0][0])).fetchall()] if hidden else []
        rows = [{"id": row_id, "role": role, "content": self.decode(raw), "timestamp": ts, "display_kind": kind,
                 "display_metadata": _meta(meta)} for row_id, role, raw, ts, kind, meta in hidden]
        return rows, live

    def usage(self, since: float, max_rows: int) -> tuple[list[dict], list[dict]]:
        """The sessions with usage active since ``since`` (newest first, at most ``max_rows``) and the
        per-model sums of the model usage rows last seen since then."""
        with self.db._read_ctx() as conn:
            srows = conn.execute(
                "SELECT id, title, source, model, billing_provider, started_at, "
                "COALESCE(last_activity_at, ended_at, started_at) AS last_active, input_tokens, output_tokens, "
                "cache_read_tokens, cache_write_tokens, reasoning_tokens, api_call_count, "
                "COALESCE(actual_cost_usd, estimated_cost_usd) AS cost FROM sessions "
                "WHERE COALESCE(last_activity_at, ended_at, started_at) >= ? "
                "AND (input_tokens > 0 OR output_tokens > 0 OR api_call_count > 0) "
                "ORDER BY last_active DESC LIMIT ?", (since, max_rows)).fetchall()
            mrows = conn.execute(
                "SELECT model, billing_provider, SUM(input_tokens), SUM(output_tokens), SUM(cache_read_tokens), "
                "SUM(cache_write_tokens), SUM(reasoning_tokens), SUM(api_call_count), "
                "SUM(CASE WHEN actual_cost_usd > 0 THEN actual_cost_usd ELSE estimated_cost_usd END) "
                "FROM session_model_usage WHERE COALESCE(last_seen, first_seen) >= ? "
                "GROUP BY model, billing_provider ORDER BY SUM(input_tokens) + SUM(output_tokens) DESC LIMIT 200",
                (since,)).fetchall()
        sessions = [_usage_row(r[0], r[1], r[2], r[3], r[4], r[5], r[6], r[7:13], r[13]) for r in srows]
        models = [{"model": r[0], "provider": r[1], "input": r[2], "output": r[3], "cache_read": r[4],
                   "cache_write": r[5], "reasoning": r[6], "calls": r[7], "cost": r[8]} for r in mrows]
        return sessions, models


class StoreReads:
    """Reads over a storage-interface handle (``persistence_assembly``)."""

    #: Sessions read per page of the usage listing, and the most pages read.
    USAGE_PAGE = 500
    USAGE_PAGES = 40

    def __init__(self, store):
        self.store = store

    def get_session(self, session_id: str) -> Optional[dict]:
        record = self.store.sessions.get(session_id)
        return record.as_session_row() if record is not None else None

    def titles(self, session_ids: Iterable[str]) -> dict[str, str]:
        """As :meth:`LegacyReads.titles`, through the listing's one-read facts of the rows."""
        ids = list(dict.fromkeys(session_ids))
        if not ids:
            return {}
        facts = getattr(self.store.sessions, "live_listing_facts", None)
        if facts is not None:
            found = {sid: row.title for sid, row in facts(ids).rows.items()}
        else:
            found = {sid: self.store.sessions.get_title(sid) for sid in ids}
        return {str(sid): title for sid, title in found.items() if isinstance(title, str) and title}

    def chat_facts(self, chat_ids: Iterable[str]) -> Optional[dict[str, tuple[str, str]]]:
        tip_titles = getattr(self.store.lineage, "tip_titles", None)
        return tip_titles(list(chat_ids)) if tip_titles is not None else None

    def compression_tip(self, session_id: str) -> str:
        return self.store.lineage.tip(session_id) or session_id

    def compression_lineage(self, session_id: str) -> list[str]:
        return list(self.store.lineage.lineage(session_id))

    def _transcript(self, session_id: str, **kw) -> list:
        from persistence.conversation.messages import TranscriptRead
        return list(self.store.messages.read_transcript(session_id, TranscriptRead(**kw)))

    #: Rows read per page when a read walks every row of a session.
    PAGE = 1000

    def _all_rows(self, session_id: str, after=None):
        """Every row of the session after row id ``after`` (all of them by default), rewound and compaction-archived
        ones included, oldest first, read in pages."""
        from persistence.conversation.messages import TranscriptView
        while True:
            page = self._transcript(session_id, view=TranscriptView.ALL, limit=self.PAGE, after_id=after)
            yield from page
            if len(page) < self.PAGE:
                return
            after = page[-1].id

    def latest_messages(self, session_id: str, limit: int) -> list[dict]:
        return [r.as_wire_row() for r in self._transcript(session_id, limit=limit, latest=True)]

    def search_messages(self, query: str, *, exclude_sources: list[str], role_filter: list[str], limit: int) -> list[dict]:
        hits = self.store.search.search_messages(query, exclude_sources=exclude_sources, role_filter=role_filter,
                                                 limit=limit)
        return [{"id": h.message_id, "session_id": h.session_id, "role": h.role, "snippet": h.snippet,
                 "timestamp": h.timestamp, "source": h.source} for h in hits or ()]

    def decode(self, raw: Any) -> Any:
        return raw

    def message_rows(self, hits: Iterable[dict]) -> list[dict]:
        out = []
        for hit in hits:
            row_id = hit.get("id")
            if not isinstance(row_id, int):
                continue
            sid = hit.get("session_id")
            if not isinstance(sid, str) or not sid:
                state = self.store.messages.message_storage_state(row_id)
                if state is None:
                    continue
                sid = state.session_id
            for r in self.store.messages.read_around(sid, row_id, window=0).window:
                if r.id == row_id:
                    out.append({"id": row_id, "display_kind": r.display_kind, "display_metadata": r.display_metadata,
                                "compressed_summary": bool(r.compressed_summary), "content": r.content})
        return out

    def written_calls(self, session_id: str) -> list[tuple[int, float, Any]]:
        return [(r.id, r.timestamp, list(r.tool_calls) if isinstance(r.tool_calls, (list, tuple)) else None)
                for r in self._all_rows(session_id) if r.role == "assistant" and r.tool_calls]

    def rewound_rows(self, session_id: str) -> tuple[list[dict], list[int]]:
        """As :meth:`LegacyReads.rewound_rows`. Every row before the newest compaction handoff is that compaction's,
        so the read starts after it: a chat with 44,000 archived rows reads its live tail, not 43 MB of archive."""
        from persistence.core.conventions import RowVisibility
        handoff_of = getattr(self.store.messages, "latest_compression_handoff_id", None)
        handoff = int(handoff_of(session_id) or 0) if handoff_of is not None else 0
        rows = [r for r in self._all_rows(session_id, after=handoff or None)
                if r.compressed_summary or r.visibility in (RowVisibility.REWOUND, RowVisibility.ACTIVE)]
        handoff = max([handoff, *(r.id for r in rows if r.compressed_summary)])
        hidden = [r for r in rows if r.visibility is RowVisibility.REWOUND and r.id > handoff]
        live = [r.id for r in rows if r.visibility is RowVisibility.ACTIVE and r.id > hidden[0].id] if hidden else []
        return [{"id": r.id, "role": r.role, "content": r.content, "timestamp": r.timestamp,
                 "display_kind": r.display_kind, "display_metadata": r.display_metadata} for r in hidden], live

    def usage(self, since: float, max_rows: int) -> tuple[list[dict], list[dict]]:
        """As :meth:`LegacyReads.usage`, except that the model sums cover the model usage of the sessions listed
        (the storage interface reads model usage per session, not by when each model was last used)."""
        from persistence.conversation.sessions import SessionOrder, SessionQuery, SessionWindow
        query = SessionQuery(include_children=True, include_subagents=True, include_archived=True, include_hidden=True,
                             project_compression_tips=False, order=SessionOrder.LAST_ACTIVE)
        found: dict[str, tuple[float, Any]] = {}
        for page in range(self.USAGE_PAGES):
            entries = self.store.sessions.list_sessions(query, SessionWindow(limit=self.USAGE_PAGE,
                                                                             offset=page * self.USAGE_PAGE))
            recent = False
            for e in entries:
                s = e.session
                last = s.last_activity_at or s.ended_at or s.started_at or 0
                if last < since:
                    continue
                recent = True
                if (s.input_tokens or 0) > 0 or (s.output_tokens or 0) > 0 or (s.api_call_count or 0) > 0:
                    found[str(s.session_id)] = (last, s)
            if len(entries) < self.USAGE_PAGE or not recent:
                break
        ordered = sorted(found.values(), key=lambda item: item[0], reverse=True)[:max_rows]
        sessions = [_usage_row(str(s.session_id), s.title, s.source, s.model, s.billing_provider, s.started_at, last,
                               (s.input_tokens, s.output_tokens, s.cache_read_tokens, s.cache_write_tokens,
                                s.reasoning_tokens, s.api_call_count),
                               s.actual_cost_usd if s.actual_cost_usd is not None else s.estimated_cost_usd)
                    for last, s in ordered]
        listed = {r["id"] for r in sessions}
        started = min((s.started_at or 0 for _last, s in ordered), default=since)
        sums: dict[tuple, list] = {}
        for u in self.store.usage_analytics.insight_model_usage(started_since=started) if listed else ():
            if u.get("session_id") not in listed:
                continue
            acc = sums.setdefault((u.get("model"), u.get("billing_provider")), [0, 0, 0, 0, 0, 0, 0.0])
            for i, key in enumerate(("input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens",
                                     "reasoning_tokens", "api_call_count")):
                acc[i] += u.get(key) or 0
            actual = u.get("actual_cost_usd")
            acc[6] += (actual if isinstance(actual, (int, float)) and actual > 0 else u.get("estimated_cost_usd") or 0)
        models = [{"model": m, "provider": p, "input": a[0], "output": a[1], "cache_read": a[2], "cache_write": a[3],
                   "reasoning": a[4], "calls": a[5], "cost": a[6]}
                  for (m, p), a in sorted(sums.items(), key=lambda kv: kv[1][0] + kv[1][1], reverse=True)[:200]]
        return sessions, models
