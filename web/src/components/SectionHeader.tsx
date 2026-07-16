// Section header: a tracked-out uppercase label, optionally prefixed with an
// "02 //" operator index. Omit `index` for a clean label with no number.
export function SectionHeader({ index, label }: { index?: number; label: string }) {
  return (
    <div className="section-header">
      {index !== undefined && (
        <>
          <span className="idx">{String(index).padStart(2, "0")}</span>
          <span className="sep">//</span>
        </>
      )}
      <span className="lbl">{label}</span>
    </div>
  );
}
