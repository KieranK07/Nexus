import { useCallback, useEffect, useState } from "react";
import type { Dashboard as DashboardData, Me } from "../lib/types";
import { getDashboard, getMorning, logout } from "../lib/api";
import { StatusBar, type View } from "./StatusBar";
import { ConsoleChat } from "./ConsoleChat";
import { NetWorthView } from "./NetWorthView";
import { MailView } from "./MailView";
import { CalendarView } from "./CalendarView";
import { TerminalView } from "./Terminal";
import { ControlView } from "./ControlView";
import { HomeView } from "./HomeView";
import { MemoryGraph } from "./MemoryGraph";
import { SettingsView } from "./SettingsView";

// Dashboard is the authenticated shell. It hosts the CONSOLE (the centered Nexus
// assistant, running on the Claude subscription) plus dedicated pages: NET WORTH
// (holdings editor), EMAIL (full mailbox), CALENDAR, TERMINAL, and CONTROL.
export function Dashboard({ me, onSignedOut }: { me: Me; onSignedOut: () => void }) {
  const [data, setData] = useState<DashboardData | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [view, setView] = useState<View>("CONSOLE");
  // The generated morning briefing replaces the static greeting line when
  // available; null means "use the static fallback from /api/dashboard".
  const [morning, setMorning] = useState<string | null>(null);

  const reload = useCallback(() => {
    getDashboard()
      .then(setData)
      .catch((e) => {
        if (String(e.message) === "unauthenticated") onSignedOut();
        else setErr(String(e.message));
      });
  }, [onSignedOut]);

  useEffect(() => {
    reload();
  }, [reload]);

  // Fetch the morning briefing once on load; on any failure or when Claude is
  // unavailable we keep the static greeting (graceful fallback).
  useEffect(() => {
    getMorning().then((m) => {
      if (m && m.available && !m.degraded && m.message) setMorning(m.message);
    });
  }, []);

  async function handleLogout() {
    if (me.csrf) await logout(me.csrf);
    onSignedOut();
  }

  if (err) return <div className="fatal">dashboard error: {err}</div>;
  if (!data) return <div className="loading">loading…</div>;

  return (
    <div className="app">
      <StatusBar active={view} onNavigate={setView} onLogout={handleLogout} />

      <main className="content">
        {view === "CONSOLE" && (
          <ConsoleChat briefing={morning ?? data.greeting.line} sub={data.greeting.sub} />
        )}
        {view === "NET WORTH" && (
          <div className="view-wrap">
            <NetWorthView csrf={me.csrf} />
          </div>
        )}
        {view === "EMAIL" && <MailView csrf={me.csrf} />}
        {view === "CALENDAR" && <CalendarView csrf={me.csrf} />}
        {view === "TERMINAL" && <TerminalView />}
        {view === "CONTROL" && <ControlView csrf={me.csrf} />}
        {view === "HOME" && <HomeView csrf={me.csrf} />}
        {view === "MEMORY" && <MemoryGraph />}
        {view === "SETTINGS" && <SettingsView csrf={me.csrf} />}
      </main>
    </div>
  );
}
