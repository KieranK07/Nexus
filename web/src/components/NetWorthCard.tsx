import type { NetWorthCardData } from "../lib/types";
import { SectionHeader } from "./SectionHeader";
import { Sparkline } from "./Sparkline";

// Compact Net Worth card for the main grid: total, 30-day delta, sparkline, and
// a staleness nudge. The full breakdown (holdings, balances, editing) lives on
// the NET WORTH tab.
export function NetWorthCard({ index, card }: { index: number; card: NetWorthCardData }) {
  return (
    <section className="card">
      <div className="card-top">
        <SectionHeader index={index} label={card.label} />
        <span className={"pill " + (card.hasDelta ? (card.deltaPositive ? "pos" : "neg") : "")}>
          {card.hasDelta ? (card.deltaPositive ? "UP" : "DOWN") : "FLAT"}
        </span>
      </div>

      <div className="nw-total">{card.total}</div>
      <div className={"nw-delta " + (card.deltaPositive ? "pos" : "neg")}>
        {card.deltaText}
        <span className="nw-delta-period"> · 30d</span>
      </div>

      <Sparkline data={card.spark} />

      {card.stale && (
        <div className="nw-nudge">
          Update balances — last updated {card.staleDays}d ago
        </div>
      )}
      {!card.equityLive && (
        <div className="card-note">No equity price key — equities show “–”.</div>
      )}
    </section>
  );
}
