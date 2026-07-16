import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./App";
import "./styles/tokens.css";
import "./styles/global.css";
import "./styles/shell.css";
import "./styles/landing.css";
import "./styles/fx.css";
import "./styles/select.css";
import "./styles/login.css";
import "./styles/ai-console.css";
import "./styles/mail-cal.css";
import "./styles/console.css";
import "./styles/memgraph.css";

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
