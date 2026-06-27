import { useCallback, useEffect, useMemo, useState } from "react";
import {
  connectGoogle,
  createEvent,
  listCalendars,
  listEvents,
  type CalEvent,
  type CalListItem,
} from "../lib/api";

// CalendarView is a full month calendar across all selected Google calendars,
// with a calendar picker and event creation. Reading the calendar list needs
// calendar.readonly; creating events needs calendar.events.

const WEEKDAYS = ["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"];

type EvSeg = { ev: CalEvent; isStart: boolean; isEnd: boolean };

export function CalendarView({ csrf }: { csrf?: string }) {
  const [month, setMonth] = useState(() => startOfMonth(new Date()));
  const [cals, setCals] = useState<CalListItem[]>([]);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [events, setEvents] = useState<CalEvent[]>([]);
  const [needConnect, setNeedConnect] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [adding, setAdding] = useState<string | null>(null); // YYYY-MM-DD or null

  const grid = useMemo(() => monthGrid(month), [month]);
  const colorOf = useMemo(() => {
    const m = new Map<string, string>();
    cals.forEach((c) => m.set(c.id, c.backgroundColor || "#43d693"));
    return m;
  }, [cals]);

  // Load the calendar list once; default-select the ones Google marks selected.
  useEffect(() => {
    listCalendars()
      .then((r) => {
        setCals(r.calendars);
        setSelected(new Set(r.calendars.filter((c) => c.selected || c.primary).map((c) => c.id)));
        setNeedConnect(false);
      })
      .catch((e) => {
        if (String(e.message).includes("not connected")) setNeedConnect(true);
        else setErr(String(e.message));
      });
  }, []);

  const refetch = useCallback(() => {
    if (selected.size === 0) {
      setEvents([]);
      return;
    }
    const timeMin = grid[0].toISOString();
    const timeMax = new Date(grid[grid.length - 1].getTime() + 86400000).toISOString();
    Promise.all([...selected].map((id) => listEvents(id, timeMin, timeMax).then((r) => r.events)))
      .then((lists) => setEvents(lists.flat()))
      .catch((e) => setErr(String(e.message)));
  }, [selected, grid]);

  useEffect(() => refetch(), [refetch]);

  // Bucket events into per-day segments. A multi-day event lands on every day it
  // covers, tagged isStart/isEnd so the bars read as one continuous span.
  const byDay = useMemo(() => {
    const m = new Map<string, EvSeg[]>();
    for (const e of events) {
      const days = eventDays(e);
      days.forEach((key, i) => {
        const seg: EvSeg = { ev: e, isStart: i === 0, isEnd: i === days.length - 1 };
        (m.get(key) ?? m.set(key, []).get(key)!).push(seg);
      });
    }
    return m;
  }, [events]);

  const toggle = (id: string) =>
    setSelected((prev) => {
      const next = new Set(prev);
      next.has(id) ? next.delete(id) : next.add(id);
      return next;
    });

  if (needConnect) {
    return (
      <div className="cal empty-connect">
        <p>Calendar is not connected.</p>
        <button type="button" className="btn" onClick={connectGoogle}>
          Connect Google
        </button>
      </div>
    );
  }

  return (
    <div className="cal">
      <aside className="cal-side">
        <button type="button" className="btn cal-new" onClick={() => setAdding(dayKey(new Date()))}>
          ＋ New event
        </button>
        <div className="cal-side-title">My calendars</div>
        <div className="cal-list">
          {cals.map((c) => (
            <label key={c.id} className="cal-pick">
              <input type="checkbox" checked={selected.has(c.id)} onChange={() => toggle(c.id)} />
              <span className="cal-swatch" style={{ background: c.backgroundColor || "#43d693" }} />
              <span className="cal-pick-name">{c.summary}</span>
            </label>
          ))}
        </div>
      </aside>

      <section className="cal-main">
        <header className="cal-head">
          <h2 className="cal-month">
            {month.toLocaleDateString([], { month: "long", year: "numeric" })}
          </h2>
          <div className="cal-nav">
            <button type="button" className="btn ghost" onClick={() => setMonth(addMonths(month, -1))}>
              ‹
            </button>
            <button type="button" className="btn ghost" onClick={() => setMonth(startOfMonth(new Date()))}>
              Today
            </button>
            <button type="button" className="btn ghost" onClick={() => setMonth(addMonths(month, 1))}>
              ›
            </button>
          </div>
        </header>

        {err && <div className="cal-err">{err}</div>}

        <div className="cal-grid">
          {WEEKDAYS.map((d) => (
            <div key={d} className="cal-dow">
              {d}
            </div>
          ))}
          {grid.map((day) => {
            const key = dayKey(day);
            const evs = byDay.get(key) ?? [];
            const outside = day.getMonth() !== month.getMonth();
            const today = key === dayKey(new Date());
            return (
              <div
                key={key}
                className={`cal-cell${outside ? " out" : ""}${today ? " today" : ""}`}
                onClick={() => setAdding(key)}
              >
                <div className="cal-cell-n">{day.getDate()}</div>
                <div className="cal-cell-evs">
                  {evs.slice(0, 4).map((seg, i) => {
                    const e = seg.ev;
                    const c = colorOf.get(e.calendarId) || "#43d693";
                    return (
                      <div
                        className={`cal-ev${seg.isStart ? " is-start" : ""}${seg.isEnd ? " is-end" : ""}`}
                        key={e.id + ":" + i}
                        title={e.summary}
                        style={{ ["--c" as string]: c }}
                      >
                        {seg.isStart && !e.allDay && <span className="cal-ev-t">{timeOf(e.start)}</span>}
                        <span className="cal-ev-s">{seg.isStart ? e.summary : " "}</span>
                      </div>
                    );
                  })}
                  {evs.length > 4 && <div className="cal-ev-more">+{evs.length - 4} more</div>}
                </div>
              </div>
            );
          })}
        </div>
      </section>

      {adding && (
        <NewEvent
          csrf={csrf}
          day={adding}
          calendars={cals.filter((c) => c.id === "primary" || selected.has(c.id))}
          onClose={() => setAdding(null)}
          onCreated={() => {
            setAdding(null);
            refetch();
          }}
        />
      )}
    </div>
  );
}

function NewEvent({
  csrf,
  day,
  calendars,
  onClose,
  onCreated,
}: {
  csrf?: string;
  day: string;
  calendars: CalListItem[];
  onClose: () => void;
  onCreated: () => void;
}) {
  const [summary, setSummary] = useState("");
  const [start, setStart] = useState(`${day}T09:00`);
  const [end, setEnd] = useState(`${day}T10:00`);
  const [calId, setCalId] = useState(calendars[0]?.id ?? "primary");
  const [busy, setBusy] = useState(false);
  const [note, setNote] = useState<string | null>(null);

  const submit = async () => {
    if (!csrf || !summary.trim()) return;
    setBusy(true);
    setNote(null);
    try {
      await createEvent(csrf, {
        summary,
        description: "",
        start: new Date(start).toISOString(),
        end: new Date(end).toISOString(),
        calendarId: calId,
      });
      onCreated();
    } catch (e) {
      setNote(String((e as Error).message));
      setBusy(false);
    }
  };

  return (
    <div className="cal-modal" onClick={onClose}>
      <div className="cal-modal-box" onClick={(e) => e.stopPropagation()}>
        <div className="composer-head">
          <span>New event</span>
          <button type="button" className="icon-btn" onClick={onClose}>
            ×
          </button>
        </div>
        <input className="input" placeholder="Title" value={summary} onChange={(e) => setSummary(e.target.value)} autoFocus />
        <label className="field-label">Start</label>
        <input className="input" type="datetime-local" value={start} onChange={(e) => setStart(e.target.value)} />
        <label className="field-label">End</label>
        <input className="input" type="datetime-local" value={end} onChange={(e) => setEnd(e.target.value)} />
        {calendars.length > 1 && (
          <select className="input" value={calId} onChange={(e) => setCalId(e.target.value)}>
            {calendars.map((c) => (
              <option key={c.id} value={c.id}>
                {c.summary}
              </option>
            ))}
          </select>
        )}
        <div className="composer-actions">
          <button type="button" className="btn" disabled={busy || !summary.trim()} onClick={submit}>
            Create
          </button>
          {note && <span className="composer-note">{note}</span>}
        </div>
      </div>
    </div>
  );
}

// --- date helpers ---

function startOfMonth(d: Date): Date {
  return new Date(d.getFullYear(), d.getMonth(), 1);
}
function addMonths(d: Date, n: number): Date {
  return new Date(d.getFullYear(), d.getMonth() + n, 1);
}
// monthGrid returns 42 days (6 weeks) starting on the Monday on/before the 1st.
function monthGrid(month: Date): Date[] {
  const first = startOfMonth(month);
  const offset = (first.getDay() + 6) % 7; // Mon=0 … Sun=6
  const start = new Date(first.getFullYear(), first.getMonth(), 1 - offset);
  return Array.from({ length: 42 }, (_, i) => new Date(start.getFullYear(), start.getMonth(), start.getDate() + i));
}
// eventDays returns the local YYYY-MM-DD keys an event covers, start → end.
// All-day end dates are exclusive (Google convention); timed events are clamped
// to whole days. Capped so a malformed range can't blow up the grid.
function eventDays(e: CalEvent): string[] {
  let start: Date;
  let lastIncl: Date;
  if (e.allDay) {
    start = parseYMD(e.start);
    const endExcl = e.end ? parseYMD(e.end) : addDays(start, 1);
    lastIncl = addDays(endExcl, -1); // exclusive → inclusive
  } else {
    start = new Date(e.start);
    const endMs = e.end ? new Date(e.end).getTime() : start.getTime();
    lastIncl = new Date(endMs - 1); // avoid spilling into the next day at 00:00
  }
  if (isNaN(start.getTime()) || isNaN(lastIncl.getTime())) return [];
  const out: string[] = [];
  let d = new Date(start.getFullYear(), start.getMonth(), start.getDate());
  const last = new Date(lastIncl.getFullYear(), lastIncl.getMonth(), lastIncl.getDate());
  while (d <= last && out.length < 60) {
    out.push(dayKey(d));
    d = addDays(d, 1);
  }
  return out.length ? out : [dayKey(start)];
}
function parseYMD(s: string): Date {
  const [y, m, d] = s.split("-").map(Number);
  return new Date(y, (m || 1) - 1, d || 1);
}
function addDays(d: Date, n: number): Date {
  return new Date(d.getFullYear(), d.getMonth(), d.getDate() + n);
}
function dayKey(d: Date): string {
  if (isNaN(d.getTime())) return "";
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`;
}
function timeOf(rfc: string): string {
  const d = new Date(rfc);
  return isNaN(d.getTime()) ? "" : d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
}
