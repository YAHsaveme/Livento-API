package domain

// PrepareCheck is one verdict of the side-effect-free prepare pre-check. A passing check may still carry a Code and
// Message when it is only a warning.
type PrepareCheck struct {
	ID      string `json:"id"`
	OK      bool   `json:"ok"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// PrepareCheckReport answers "would preparing this stream succeed now?". It is read-only: it starts nothing,
// writes nothing and spends no credit. OK is true only when every check passes.
type PrepareCheckReport struct {
	OK     bool           `json:"ok"`
	Checks []PrepareCheck `json:"checks"`
	// ScriptRequired is true for a merchant-preparation (P0) stream: the caller adds the script checks.
	ScriptRequired bool `json:"-"`
}
