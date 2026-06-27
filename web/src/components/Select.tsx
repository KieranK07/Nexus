import { useEffect, useId, useRef, useState } from "react";

// Select is a custom, accessible dropdown that replaces the native <select> so
// the open list can actually be styled to match the console (native option lists
// are unstyleable). It is a listbox: button trigger + popover, full keyboard
// support (↑/↓/Home/End/Enter/Esc), click-outside close, and aria wiring.
//
// ponytail: in-flow absolute popover, no portal / floating-ui. It opens downward
// and scrolls past ~9 items; add a flip/portal only if one ever clips badly.

export type Option = { value: string; label: string };

export function Select({
  value,
  options,
  onChange,
  className = "",
  ariaLabel,
  align = "left",
}: {
  value: string;
  options: Option[];
  onChange: (v: string) => void;
  className?: string;
  ariaLabel?: string;
  align?: "left" | "right";
}) {
  const [open, setOpen] = useState(false);
  const [active, setActive] = useState(0);
  const rootRef = useRef<HTMLDivElement>(null);
  const listRef = useRef<HTMLDivElement>(null);
  const listId = useId();

  const selectedIdx = Math.max(0, options.findIndex((o) => o.value === value));
  const current = options[selectedIdx] ?? options[0];

  // Close on any outside pointer / Escape.
  useEffect(() => {
    if (!open) return;
    const onDoc = (e: MouseEvent) => {
      if (rootRef.current && !rootRef.current.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("mousedown", onDoc);
    return () => document.removeEventListener("mousedown", onDoc);
  }, [open]);

  // When opening, highlight the current value and scroll it into view.
  useEffect(() => {
    if (open) {
      setActive(selectedIdx);
      requestAnimationFrame(() => {
        listRef.current?.querySelector<HTMLElement>('[data-active="true"]')?.scrollIntoView({ block: "nearest" });
      });
    }
  }, [open, selectedIdx]);

  const choose = (i: number) => {
    onChange(options[i].value);
    setOpen(false);
  };

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (!open) {
      if (e.key === "ArrowDown" || e.key === "Enter" || e.key === " ") {
        e.preventDefault();
        setOpen(true);
      }
      return;
    }
    switch (e.key) {
      case "ArrowDown":
        e.preventDefault();
        setActive((i) => Math.min(options.length - 1, i + 1));
        break;
      case "ArrowUp":
        e.preventDefault();
        setActive((i) => Math.max(0, i - 1));
        break;
      case "Home":
        e.preventDefault();
        setActive(0);
        break;
      case "End":
        e.preventDefault();
        setActive(options.length - 1);
        break;
      case "Enter":
      case " ":
        e.preventDefault();
        choose(active);
        break;
      case "Escape":
        e.preventDefault();
        setOpen(false);
        break;
      case "Tab":
        setOpen(false);
        break;
    }
  };

  return (
    <div className={`sel ${className}`} ref={rootRef}>
      <button
        type="button"
        className={"sel-trigger" + (open ? " open" : "")}
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-label={ariaLabel}
        onClick={() => setOpen((o) => !o)}
        onKeyDown={onKeyDown}
      >
        <span className="sel-value">{current?.label}</span>
        <span className="sel-arrow" aria-hidden>
          ▾
        </span>
      </button>
      {open && (
        <div className={"sel-pop" + (align === "right" ? " right" : "")} role="listbox" id={listId} ref={listRef}>
          {options.map((o, i) => (
            <button
              type="button"
              key={o.value}
              role="option"
              aria-selected={o.value === value}
              data-active={i === active}
              className={"sel-opt" + (i === active ? " active" : "") + (o.value === value ? " selected" : "")}
              onMouseEnter={() => setActive(i)}
              onClick={() => choose(i)}
            >
              <span className="sel-opt-label">{o.label}</span>
              {o.value === value && <span className="sel-check">✓</span>}
            </button>
          ))}
        </div>
      )}
    </div>
  );
}
