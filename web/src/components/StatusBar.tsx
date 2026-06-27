import { useEffect, useState } from "react";

export const NAV = ["CONSOLE", "NET WORTH", "EMAIL", "CALENDAR", "TERMINAL", "CONTROL", "HOME", "MEMORY", "SETTINGS"] as const;
export type View = (typeof NAV)[number];

export function StatusBar({
  active,
  onNavigate,
  onLogout,
}: {
  active: View;
  onNavigate: (v: View) => void;
  onLogout: () => void;
}) {
  const [now, setNow] = useState(() => new Date());
  useEffect(() => {
    const id = setInterval(() => setNow(new Date()), 1000);
    return () => clearInterval(id);
  }, []);

  return (
    <header className="statusbar">
      <div className="statusbar-inner">
        <div className="brand">
          NEXUS<span className="pos">.</span>
        </div>

        <nav className="nav">
          {NAV.map((n) => (
            <button
              key={n}
              type="button"
              className={n === active ? "nav-item active" : "nav-item"}
              onClick={() => onNavigate(n)}
            >
              {n}
            </button>
          ))}
        </nav>

        <div className="clock">
          <span className="clock-time">{now.toLocaleTimeString([], { hour12: false })}</span>
          <span className="clock-date">
            {now.toLocaleDateString([], { day: "2-digit", month: "short" }).toUpperCase()}
          </span>
          <button className="logout" type="button" onClick={onLogout} title="Log out">
            ⏻
          </button>
        </div>
      </div>
    </header>
  );
}
