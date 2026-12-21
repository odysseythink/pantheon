package core

import "testing"

func TestValidReasoningLevel(t *testing.T) {
	for _, level := range ReasoningLevels {
		if !ValidReasoningLevel(string(level)) {
			t.Fatalf("canonical level %q reported invalid", level)
		}
	}
	for _, s := range []string{"", "Default", "OFF", "ultra", "none"} {
		if ValidReasoningLevel(s) {
			t.Fatalf("%q should not be a canonical level", s)
		}
	}
}

func TestReasoningRankOrder(t *testing.T) {
	// Default and Off are states below the effort rungs.
	if ReasoningRank("default") >= ReasoningRank("minimal") {
		t.Fatalf("default must rank below minimal")
	}
	if ReasoningRank("off") >= ReasoningRank("low") {
		t.Fatalf("off must rank below low")
	}
	if !(ReasoningRank("low") < ReasoningRank("medium") && ReasoningRank("medium") < ReasoningRank("high") && ReasoningRank("high") < ReasoningRank("xhigh") && ReasoningRank("xhigh") < ReasoningRank("max")) {
		t.Fatalf("effort rungs out of order")
	}
	if ReasoningRank("unknown") != len(ReasoningLevels) {
		t.Fatalf("unknown levels must rank above max")
	}
}

func TestClampReasoningLevel(t *testing.T) {
	allowed := []string{"off", "low", "medium", "high", "xhigh", "max"}
	if got := ClampReasoningLevel("high", allowed); got != ReasoningHigh {
		t.Fatalf("in-range level must pass through, got %q", got)
	}
	if got := ClampReasoningLevel("max", []string{"off", "low", "medium"}); got != ReasoningMedium {
		t.Fatalf("above-range level must clamp down, got %q", got)
	}
	if got := ClampReasoningLevel("minimal", allowed); got != ReasoningOff {
		t.Fatalf("below-range level must clamp to weakest allowed, got %q", got)
	}
	if got := ClampReasoningLevel("default", allowed); got != ReasoningOff {
		t.Fatalf("default with no explicit default in allowed clamps to weakest, got %q", got)
	}
	if got := ClampReasoningLevel("", []string{"low"}); got != ReasoningLow {
		t.Fatalf("empty level resolves to weakest allowed, got %q", got)
	}
	if got := ClampReasoningLevel("high", nil); got != ReasoningDefault {
		t.Fatalf("empty allowed falls back to Default, got %q", got)
	}
	if got := ClampReasoningLevel("nonsense", []string{"low", "high"}); got != ReasoningLow {
		t.Fatalf("unknown level resolves to weakest allowed, got %q", got)
	}
}
