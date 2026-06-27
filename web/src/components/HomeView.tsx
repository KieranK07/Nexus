import { useCallback, useEffect, useState } from "react";
import { connectSmartThings, listDevices, toggleDevice, type HomeDevice } from "../lib/api";

// HomeView controls smart-home devices through SmartThings. The Go module talks
// the SmartThings cloud API (OAuth, refresh token encrypted at rest), so it
// reaches devices on any network — including plugs behind a second router.
export function HomeView({ csrf }: { csrf?: string }) {
  const [devices, setDevices] = useState<HomeDevice[]>([]);
  const [loading, setLoading] = useState(true);
  const [err, setErr] = useState<string | null>(null);
  const [needConnect, setNeedConnect] = useState(false);
  const [busy, setBusy] = useState<string | null>(null);

  const reload = useCallback(() => {
    setLoading(true);
    listDevices()
      .then((r) => {
        setDevices(r.devices || []);
        setErr(null);
        setNeedConnect(false);
      })
      .catch((e) => {
        if (String(e.message).includes("not connected")) setNeedConnect(true);
        else setErr(String(e.message));
      })
      .finally(() => setLoading(false));
  }, []);

  useEffect(() => reload(), [reload]);

  if (needConnect) {
    return (
      <div className="view-wrap empty-connect">
        <p>SmartThings is not connected.</p>
        <button type="button" className="btn" onClick={connectSmartThings}>
          Connect SmartThings
        </button>
      </div>
    );
  }

  const flip = async (d: HomeDevice) => {
    if (!csrf) return;
    setBusy(d.id);
    // optimistic
    setDevices((p) => p.map((x) => (x.id === d.id ? { ...x, on: !x.on } : x)));
    try {
      await toggleDevice(csrf, d.id, !d.on);
    } catch (e) {
      setDevices((p) => p.map((x) => (x.id === d.id ? { ...x, on: d.on } : x))); // revert
      setErr(String((e as Error).message));
    } finally {
      setBusy(null);
    }
  };

  return (
    <div className="view-wrap ctrl">
      <div className="ctrl-head">
        <h2 className="card-title">Smart home</h2>
        <button type="button" className="btn" onClick={reload} disabled={loading}>
          {loading ? "Loading…" : "↻ Refresh"}
        </button>
      </div>

      {err && <div className="ctrl-err">{err}</div>}

      <div className="home-grid">
        {devices.length === 0 && !loading && !err ? (
          <p className="card-line">No devices found in SmartThings.</p>
        ) : (
          devices.map((d) => (
            <button
              key={d.id}
              type="button"
              className={`card home-dev ${d.on ? "on" : "off"}`}
              disabled={busy === d.id || !csrf}
              onClick={() => flip(d)}
              title={d.alias}
            >
              <span className={`home-dot ${d.on ? "on" : "off"}`} />
              <span className="home-dev-main">
                <span className="home-dev-name">{d.alias}</span>
                <span className="home-dev-sub">{d.kind === "bulb" ? "Bulb" : "Plug"}</span>
              </span>
              <span className="home-state">{d.on ? "ON" : "OFF"}</span>
            </button>
          ))
        )}
      </div>
    </div>
  );
}
