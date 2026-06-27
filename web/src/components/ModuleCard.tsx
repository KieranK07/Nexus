import type { Card } from "../lib/types";
import { SectionHeader } from "./SectionHeader";

// Generic renderer for any module Card. Because every module's card flows
// through this one component, registering a new module on the backend makes its
// card appear with no frontend changes.
export function ModuleCard({ index, card }: { index: number; card: Card }) {
  return (
    <section className="card">
      <div className="card-top">
        <SectionHeader index={index} label={card.label} />
        {card.status && (
          <span className={"pill " + (card.positive ? "pos" : "neg")}>{card.status}</span>
        )}
      </div>

      <h2 className="card-title">{card.title}</h2>

      {card.metrics && card.metrics.length > 0 && (
        <div className="metrics">
          {card.metrics.map((m) => (
            <div className="metric" key={m.label}>
              <div className="metric-label">{m.label}</div>
              <div className="metric-value">{m.value}</div>
              {m.delta && (
                <div className={"metric-delta " + (m.positive ? "pos" : "neg")}>{m.delta}</div>
              )}
            </div>
          ))}
        </div>
      )}

      {card.lines && card.lines.length > 0 && (
        <div className="card-lines">
          {card.lines.map((l, i) => (
            <div className="card-line" key={i}>
              {l}
            </div>
          ))}
        </div>
      )}

      {card.note && <div className="card-note">{card.note}</div>}
    </section>
  );
}
