package modelcatalog

import (
	"encoding/json"
	"testing"
)

// TestValueJSONRoundTrip pins the storage/wire encoding of Value: present
// values encode as the bare data, absent values as null — so repositories and
// hosts can round-trip models without wrapper objects.
func TestValueJSONRoundTrip(t *testing.T) {
	m := Model{
		ID:            "glm-5.3",
		Name:          Value[string]{Data: "GLM-5.3", Present: true},
		ContextWindow: Value[int]{Data: 128000, Present: true},
		// MaxInputTokens absent → null.
		Reasoning: Value[bool]{Data: false, Present: true},
		Input:     Value[[]string]{Data: []string{"text"}, Present: true},
		ReasoningConfig: Value[ReasoningConfig]{
			Data:    ReasoningConfig{Efforts: []string{"low", "high"}, ToggleOnly: false},
			Present: true,
		},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// Present values encode as the bare data (not wrapper objects); absent
	// values encode as null.
	var probe map[string]any
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if probe["name"] != "GLM-5.3" {
		t.Fatalf("present value must encode as bare data, got %v", probe["name"])
	}
	if raw2, _ := json.Marshal(probe["max_input_tokens"]); raw2[0] != 'n' { // null
		t.Fatalf("absent value must encode as null, got %s", raw2)
	}
	var back Model
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !back.Name.Present || back.Name.Data != "GLM-5.3" {
		t.Fatalf("name = %+v", back.Name)
	}
	if !back.ContextWindow.Present || back.ContextWindow.Data != 128000 {
		t.Fatalf("context = %+v", back.ContextWindow)
	}
	if back.MaxInputTokens.Present {
		t.Fatalf("absent field must stay absent, got %+v", back.MaxInputTokens)
	}
	if !back.Reasoning.Present || back.Reasoning.Data != false {
		t.Fatalf("explicit false must round-trip, got %+v", back.Reasoning)
	}
	if len(back.Input.Data) != 1 || back.Input.Data[0] != "text" {
		t.Fatalf("input = %+v", back.Input)
	}
	if !back.ReasoningConfig.Present || len(back.ReasoningConfig.Data.Efforts) != 2 {
		t.Fatalf("reasoning config = %+v", back.ReasoningConfig)
	}

	// null decodes as absent, not zero.
	var absent Model
	if err := json.Unmarshal([]byte(`{"max_input_tokens":null}`), &absent); err != nil {
		t.Fatalf("null decode: %v", err)
	}
	if absent.MaxInputTokens.Present {
		t.Fatalf("null must decode as absent, got %+v", absent.MaxInputTokens)
	}
}
