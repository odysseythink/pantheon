package core

// ReasoningLevel is the canonical, provider-agnostic reasoning-effort ladder.
//
// Every surface that talks about reasoning effort — catalog metadata
// (Model.ReasoningLevels / modelcatalog.ReasoningConfig.Efforts), provider
// request options, and the apps' pickers — should name levels from this set.
// The per-provider packages keep their own wire enums; they translate FROM
// this ladder (see ReasoningLevel.Wire mapping helpers and each provider's
// convert path), never the other way around.
//
// Semantics (mirrors the app's reasoning-control contract):
//
//	default — send nothing reasoning-related; the provider's server-side
//	          default applies. This is the "未设置/沿用默认" state, and the
//	          zero value of the ladder: an unset level must never be
//	          persisted as "off".
//	off     — force-send the provider's explicit disable parameters where
//	          the provider supports them; where it does not (e.g. some
//	          effort-only models), callers fall back to Default.
//	minimal…max — the effort ladder, ordered weakest to strongest. Not every
//	          model offers every rung; supported rungs come from the model's
//	          catalog metadata (ReasoningLevels), and callers clamp to it.
type ReasoningLevel string

const (
	// ReasoningDefault sends no reasoning parameters (server-side default).
	ReasoningDefault ReasoningLevel = "default"
	// ReasoningOff explicitly disables reasoning where the provider allows it.
	ReasoningOff ReasoningLevel = "off"
	// ReasoningMinimal is the weakest explicit effort some providers expose.
	ReasoningMinimal ReasoningLevel = "minimal"
	// ReasoningLow is a low effort.
	ReasoningLow ReasoningLevel = "low"
	// ReasoningMedium is the conventional middle effort and the usual default.
	ReasoningMedium ReasoningLevel = "medium"
	// ReasoningHigh is a high effort.
	ReasoningHigh ReasoningLevel = "high"
	// ReasoningXHigh is above High where supported.
	ReasoningXHigh ReasoningLevel = "xhigh"
	// ReasoningMax is the strongest effort where supported.
	ReasoningMax ReasoningLevel = "max"
)

// ReasoningLevels lists the canonical ladder from weakest to strongest,
// Default and Off first (they are states, not efforts).
var ReasoningLevels = []ReasoningLevel{
	ReasoningDefault,
	ReasoningOff,
	ReasoningMinimal,
	ReasoningLow,
	ReasoningMedium,
	ReasoningHigh,
	ReasoningXHigh,
	ReasoningMax,
}

// ReasoningEfforts lists only the explicit effort rungs (no Default/Off);
// this is the shape catalog metadata (ReasoningConfig.Efforts) uses.
var ReasoningEfforts = ReasoningLevels[2:]

// ValidReasoningLevel reports whether s names a level on the canonical ladder.
func ValidReasoningLevel(s string) bool {
	for _, level := range ReasoningLevels {
		if string(level) == s {
			return true
		}
	}
	return false
}

// ReasoningRank returns the ladder position of s (Default lowest). Unknown
// values rank above Max, so clamping never promotes an unknown level.
func ReasoningRank(s string) int {
	for i, level := range ReasoningLevels {
		if string(level) == s {
			return i
		}
	}
	return len(ReasoningLevels)
}

// ClampReasoningLevel narrows s to the strongest level in allowed that is not
// above it on the ladder; when nothing allowed qualifies it returns the
// weakest allowed level, and the canonical Default when allowed is empty or
// s is empty/unknown.
func ClampReasoningLevel(s string, allowed []string) ReasoningLevel {
	if len(allowed) == 0 {
		return ReasoningDefault
	}
	if s == "" || !ValidReasoningLevel(s) {
		return ReasoningLevel(allowed[0])
	}
	rank := ReasoningRank(s)
	fallback := ReasoningLevel(allowed[0])
	for _, a := range allowed {
		if ReasoningRank(a) <= rank {
			fallback = ReasoningLevel(a)
		}
	}
	return fallback
}
