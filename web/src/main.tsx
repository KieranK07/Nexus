import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./App";
// JetBrains Mono, vendored via @fontsource so Vite bundles the woff2 into the
// go:embed binary — no CDN, works offline behind the tunnel CSP.
import "@fontsource/jetbrains-mono/400.css";
import "@fontsource/jetbrains-mono/700.css";
import "./styles/tokens.css";
import "./styles/global.css";
import "./styles/shell.css";
import "./styles/landing.css";
import "./styles/select.css";
import "./styles/login.css";
import "./styles/ai-console.css";
import "./styles/mail-cal.css";
import "./styles/console.css";
import "./styles/memgraph.css";
import "./styles/advisor.css";

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
