import { useCallback, useEffect, useState } from "react";
import type { Me } from "./lib/types";
import { getMe } from "./lib/api";
import { Login } from "./components/Login";
import { Dashboard } from "./components/Dashboard";

export function App() {
  const [me, setMe] = useState<Me | null>(null);

  const refresh = useCallback(async () => {
    setMe(await getMe());
  }, []);

  useEffect(() => {
    refresh();
  }, [refresh]);

  // Bare dark screen while the auth check is in flight — the same blank the boot
  // intro fades the robot onto, so no spinner flashes before the boot halo.
  if (me === null) return <div className="boot-blank" aria-hidden="true" />;
  if (!me.authenticated) return <Login me={me} onAuthed={refresh} />;
  return <Dashboard me={me} onSignedOut={refresh} />;
}
