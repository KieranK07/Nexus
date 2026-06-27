import { useEffect, useRef } from "react";
import { marked } from "marked";
import hljs from "highlight.js";
import DOMPurify from "dompurify";
import "highlight.js/styles/github-dark.css";

// Markdown renders assistant prose the way claude.ai does: GFM → HTML, but
// SANITIZED before it ever touches the DOM (model output is untrusted), then
// syntax-highlighted with a copy button per code block. We only call
// marked.parse (stable across versions) and do highlighting/affordances in an
// effect, so a marked renderer-API change can't break us.
marked.use({ gfm: true, breaks: true });

export function Markdown({ text }: { text: string }) {
  const ref = useRef<HTMLDivElement>(null);
  const html = DOMPurify.sanitize(marked.parse(text, { async: false }) as string);

  useEffect(() => {
    const root = ref.current;
    if (!root) return;
    root.querySelectorAll<HTMLElement>("pre code").forEach((code) => {
      hljs.highlightElement(code);
      const pre = code.parentElement;
      if (!pre || pre.querySelector(".cb-copy")) return;
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "cb-copy";
      btn.textContent = "Copy";
      btn.onclick = () => {
        navigator.clipboard.writeText(code.textContent || "");
        btn.textContent = "Copied";
        setTimeout(() => (btn.textContent = "Copy"), 1200);
      };
      pre.appendChild(btn);
    });
    // Any links Claude emits open in a new tab, never replacing the dashboard.
    root.querySelectorAll("a").forEach((a) => {
      a.setAttribute("target", "_blank");
      a.setAttribute("rel", "noopener noreferrer");
    });
  }, [html]);

  return <div className="md" ref={ref} dangerouslySetInnerHTML={{ __html: html }} />;
}
