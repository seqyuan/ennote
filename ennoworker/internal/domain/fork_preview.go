package domain

// ForkPreview reports what a Graph fork WOULD carry and what it would re-run,
// without creating a run. It exists so the reader can see the cost before agreeing
// to it: a report returned after the fork is created arrives once the run has
// already started spending, which is too late to decide.
//
// Carrying is gated on frozen execution identity, so switching models re-runs the
// tasks using that Hero. This is partial continuation, not lossless model switching.
type ForkPreview struct {
	FromTask   string      `json:"fromTask"`
	ToRevision string      `json:"toRevision,omitempty"`
	Carried    []string    `json:"carried"`
	Rerun      []ForkRerun `json:"rerun"`
}

// ForkRerun names one task that would run and why. The reason is for the reader,
// not a stable code: it says which part of the decision applied.
type ForkRerun struct {
	Task   string `json:"task"`
	Reason string `json:"reason"`
}
