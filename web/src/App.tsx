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

  if (me === null) return <div className="loading">connecting…</div>;
  if (!me.authenticated) return <Login me={me} onAuthed={refresh} />;
  return <Dashboard me={me} onSignedOut={refresh} />;
}
