import { useState } from "react";
import { connectGoogle, disconnectGoogle } from "../lib/api";
import { getLoadImages, setLoadImages } from "../lib/settings";

// SettingsView is the dashboard's preferences page: Google connection management
// and client-side toggles.
export function SettingsView({ csrf }: { csrf?: string }) {
  const [loadImages, setLoad] = useState(getLoadImages());
  const [note, setNote] = useState<string | null>(null);

  const toggleImages = () => {
    const next = !loadImages;
    setLoad(next);
    setLoadImages(next);
  };

  const disconnect = async () => {
    if (!csrf) return;
    try {
      await disconnectGoogle(csrf);
      setNote("Google disconnected.");
    } catch (e) {
      setNote(String((e as Error).message));
    }
  };

  return (
    <div className="view-wrap settings">
      <section className="card">
        <h2 className="card-title">Google account</h2>
        <p className="card-line">
          Reconnect to re-grant permissions — do this after Nexus adds features that
          need new access (e.g. sending mail or listing calendars). Disconnect to
          revoke Nexus's access to Gmail and Calendar entirely.
        </p>
        <div className="card-actions">
          <button type="button" className="btn" onClick={connectGoogle}>
            Reconnect Google
          </button>
          <button type="button" className="btn ghost danger" onClick={disconnect}>
            Disconnect
          </button>
        </div>
        {note && <div className="card-note">{note}</div>}
      </section>

      <section className="card">
        <h2 className="card-title">Email</h2>
        <label className="check">
          <input type="checkbox" checked={loadImages} onChange={toggleImages} />
          Load remote images in emails
        </label>
        <p className="card-note">
          Off by default — remote images can silently report when you open a message.
          Turn this on to display images in HTML emails.
        </p>
      </section>
    </div>
  );
}
