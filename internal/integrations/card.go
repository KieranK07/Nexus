package integrations

// Card is the recommended dashboard payload shape returned by a Module's Data
// method. The frontend renders any Card generically — title, a mono section
// label, an optional status pill, a metrics grid, free-text lines, and a note —
// so a new module's card appears with no frontend changes. Modules are free to
// return their own richer payloads later; the generic renderer covers the
// common case and proves the registry seam.
type Card struct {
	// Title is the human-readable card heading (e.g. "Session").
	Title string `json:"title"`
	// Label is the tracked-out mono section label (e.g. "SESSION"); the
	// frontend prefixes it with the card index → "02 // SESSION".
	Label string `json:"label"`
	// Status is an optional pill (e.g. "LIVE", "STALE").
	Status string `json:"status,omitempty"`
	// Positive tints the status pill green when true, muted-red when false.
	Positive bool `json:"positive,omitempty"`
	// Metrics is an optional grid of labelled values with deltas.
	Metrics []Metric `json:"metrics,omitempty"`
	// Lines is optional free text rendered one per row.
	Lines []string `json:"lines,omitempty"`
	// Note is an optional dim footnote.
	Note string `json:"note,omitempty"`
}

// Metric is one labelled value in a Card's metrics grid.
type Metric struct {
	Label    string `json:"label"`
	Value    string `json:"value"`
	Delta    string `json:"delta,omitempty"`
	Positive bool   `json:"positive,omitempty"`
}
