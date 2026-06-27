// Operator-terminal section header: "02 // SESSION" — index + // + tracked-out
// uppercase label.
export function SectionHeader({ index, label }: { index: number; label: string }) {
  return (
    <div className="section-header">
      <span className="idx">{String(index).padStart(2, "0")}</span>
      <span className="sep">//</span>
      <span className="lbl">{label}</span>
    </div>
  );
}
