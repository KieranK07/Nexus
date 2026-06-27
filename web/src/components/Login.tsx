import { useState } from "react";
import type { Me } from "../lib/types";
import { enrollPasskey, loginPasskey } from "../lib/webauthn";
import { recover } from "../lib/api";

type Msg = { text: string; kind: "ok" | "err" | "" };

export function Login({ me, onAuthed }: { me: Me; onAuthed: () => void }) {
  const [msg, setMsg] = useState<Msg>({ text: "", kind: "" });
  const [setupToken, setSetupToken] = useState("");
  const [recoveryCode, setRecoveryCode] = useState("");
  const [busy, setBusy] = useState(false);

  async function run(fn: () => Promise<void>) {
    setBusy(true);
    try {
      await fn();
    } catch (e) {
      setMsg({ text: String((e as Error).message || e), kind: "err" });
    } finally {
      setBusy(false);
    }
  }

  const doLogin = () =>
    run(async () => {
      await loginPasskey();
      onAuthed();
    });

  const doEnroll = () =>
    run(async () => {
      if (!setupToken) throw new Error("Enter the setup token first.");
      const code = await enrollPasskey(setupToken);
      setMsg({
        text: `Passkey enrolled. RECOVERY CODE (shown once — save it now): ${code}. Then remove NEXUS_SETUP_TOKEN and restart.`,
        kind: "ok",
      });
      // Stay on this screen so the recovery code remains visible; user clicks
      // Log in next.
    });

  const doRecover = () =>
    run(async () => {
      if (!recoveryCode) throw new Error("Enter your recovery code.");
      const m = await recover(recoveryCode);
      setMsg({ text: m, kind: "ok" });
      onAuthed();
    });

  return (
    <div className="auth-wrap">
      <section className="auth-card">
        <div className="section-header">
          <span className="idx">01</span>
          <span className="sep">//</span>
          <span>AUTH</span>
        </div>
        <h1 className="auth-title">
          NEXUS<span className="pos">.</span>
        </h1>
        <p className="auth-state">
          {me.enrolled ? "Passkey enrolled — sign in to continue." : "No passkey enrolled yet."}
        </p>

        <button className="btn primary" type="button" disabled={busy} onClick={doLogin}>
          Log in with passkey
        </button>

        {!me.enrolled && (
          <div className="auth-block">
            <div className="auth-block-label">First-time enrollment</div>
            <input
              className="input"
              type="password"
              placeholder="NEXUS_SETUP_TOKEN"
              value={setupToken}
              onChange={(e) => setSetupToken(e.target.value)}
            />
            <button className="btn" type="button" disabled={busy} onClick={doEnroll}>
              Enroll passkey
            </button>
          </div>
        )}

        <details className="auth-details">
          <summary>Use recovery code</summary>
          <input
            className="input"
            type="text"
            placeholder="XXXXX-XXXXX-XXXXX-XXXXX"
            value={recoveryCode}
            onChange={(e) => setRecoveryCode(e.target.value)}
          />
          <button className="btn" type="button" disabled={busy} onClick={doRecover}>
            Recover
          </button>
        </details>

        {msg.text && <pre className={"auth-out " + msg.kind}>{msg.text}</pre>}
      </section>
    </div>
  );
}
