// Package modelcatalog provides the shared model catalog domain model: typed
// snapshots, per-field source merge, and the refresh orchestration that hosts
// (odyBox, odyGame) embed with their own storage.
//
// The catalog is a pure value pipeline: sources produce Observations keyed by
// (SourceID, Scope), Merge combines a seed, a per-site policy and the
// committed observations into a new Snapshot, and the Service owns
// commit-then-publish orchestration. Credentials never enter this package's
// state.
package modelcatalog

import (
	"encoding/json"
	"time"
)

// SourceID identifies a catalog source. The built-in IDs are models.dev,
// pi.dev, catwalk and vendor; hosts may register their own.
type SourceID string

const (
	SourceModelsDev SourceID = "models.dev"
	SourcePiDev     SourceID = "pi.dev"
	SourceCatwalk   SourceID = "catwalk"
	SourceVendor    SourceID = "vendor"
	// SourceSeed marks values authored by the reviewed seed snapshot.
	SourceSeed SourceID = "seed"
)

// Key identifies one independent observation of a source. Public sources use
// the remote provider id as Scope; vendor observations use the local site ID.
type Key struct {
	Source SourceID `json:"source"`
	Scope  string   `json:"scope"`
}

// Field is a model JSON field the merge tracks per-origin. Values are the
// model JSON field names; sub-fields use dotted paths.
type Field string

const (
	FieldName             Field = "name"
	FieldContextWindow    Field = "context_window"
	FieldMaxInputTokens   Field = "max_input_tokens"
	FieldMaxOutputTokens  Field = "max_output_tokens"
	FieldInput            Field = "input"
	FieldReasoning        Field = "reasoning"
	FieldReasoningConfig  Field = "reasoning_config"
	FieldReasoningEfforts Field = "reasoning_config.efforts"
	FieldReasoningToggle  Field = "reasoning_config.toggle_only"
	FieldReasoningAdapter Field = "reasoning_config.adapter"
	FieldDefaultMode      Field = "reasoning_config.default_mode"
	FieldDefaultEffort    Field = "reasoning_config.default_effort"
)

// Value distinguishes missing (Present=false) from explicit false, zero and
// empty collections.
type Value[T any] struct {
	Data    T
	Present bool
}

// MarshalJSON encodes present values as the bare data and absent values as
// null, so storage and wire formats stay unwrapped.
func (v Value[T]) MarshalJSON() ([]byte, error) {
	if !v.Present {
		return []byte("null"), nil
	}
	return json.Marshal(v.Data)
}

// UnmarshalJSON decodes null as absent and anything else as a present value.
func (v *Value[T]) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*v = Value[T]{}
		return nil
	}
	if err := json.Unmarshal(data, &v.Data); err != nil {
		return err
	}
	v.Present = true
	return nil
}

// Origin records which observation supplied a value.
type Origin struct {
	Key         Key       `json:"key"`
	ConfirmedAt time.Time `json:"confirmed_at"`
}

// Candidate pairs a typed value with its origin.
type Candidate[T any] struct {
	Value  Value[T]
	Origin Origin
}

// ReasoningConfig is the normalized thinking configuration hosts project into
// their model settings.
type ReasoningConfig struct {
	Adapter       string   `json:"adapter,omitempty"`
	DefaultMode   string   `json:"default_mode,omitempty"`
	DefaultEffort string   `json:"default_effort,omitempty"`
	Efforts       []string `json:"efforts,omitempty"`
	ToggleOnly    bool     `json:"toggle_only,omitempty"`
}

// Model is a normalized catalog model. Raw keeps the source-verified original
// fields for audit and round-trip.
type Model struct {
	ID              string                 `json:"id"`
	Name            Value[string]          `json:"name"`
	ContextWindow   Value[int]             `json:"context_window"`
	MaxInputTokens  Value[int]             `json:"max_input_tokens"`
	MaxOutputTokens Value[int]             `json:"max_output_tokens"`
	Input           Value[[]string]        `json:"input"`
	Reasoning       Value[bool]            `json:"reasoning"`
	ReasoningConfig Value[ReasoningConfig] `json:"reasoning_config"`
	Raw             json.RawMessage        `json:"raw,omitempty"`
}

// ResolvedModel is a model as it landed in one site: the merged body, whether
// it is active in the default catalog, and per-field origins for auditing
// conflicts.
type ResolvedModel struct {
	Model
	Active  bool             `json:"active"`
	Origins map[Field]Origin `json:"origins,omitempty"`
}

// Site is one local configuration site (a preset binding target) with its
// stable display metadata (Raw) and resolved models in stable order.
type Site struct {
	ID     string          `json:"id"`
	Raw    json.RawMessage `json:"raw,omitempty"`
	Models []ResolvedModel `json:"models"`
}

// Snapshot is a full catalog view.
type Snapshot struct {
	Sites []Site `json:"sites"`
}

// Models returns caller-owned copies of the site's active models in stable
// order. Unknown sites return nil.
func (s Snapshot) Models(siteID string) []ResolvedModel {
	var out []ResolvedModel
	for _, site := range s.Sites {
		if site.ID != siteID {
			continue
		}
		for _, m := range site.Models {
			if m.Active {
				m.Model = cloneModel(m.Model)
				m.Origins = copyOrigins(m.Origins)
				out = append(out, m)
			}
		}
	}
	return out
}

func copyOrigins(in map[Field]Origin) map[Field]Origin {
	if in == nil {
		return nil
	}
	out := make(map[Field]Origin, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// Seed is the reviewed baseline a host embeds.
type Seed struct {
	Version  string   `json:"version"`
	Snapshot Snapshot `json:"snapshot"`
}

// Policy is the merge configuration: which sources feed which site, the
// per-field source priority overrides, and hand-reviewed pins.
type Policy struct {
	Version int                   `json:"version"`
	Sites   map[string]SitePolicy `json:"sites"`
}

// SitePolicy configures one site.
type SitePolicy struct {
	// Bindings are tried in order; the first one whose observation contains
	// the model is the primary source for that model's body.
	Bindings []Binding
	// FieldOrder overrides the per-field source priority for this site only.
	FieldOrder map[Field][]SourceID
	// Pins are hand-reviewed values; a pinned model's present fields win over
	// every source. Keyed by case-insensitive model match key.
	Pins map[string]Model
	// AllowModel filters discoveries while retaining explicitly seeded models.
	AllowModel func(id string) bool
}

// Binding connects a site to one source observation. AllowAdd decides whether
// this binding may introduce models the site does not know yet; wildcard
// catalogs bind with AllowAdd=false. A vendor binding's Key.Scope is the
// site's own ID.
type Binding struct {
	Key      Key
	AllowAdd bool
}

// Observation is one source's verified view of a scope. Models keep their
// raw fields; Unavailable marks an authoritative empty/failed read so the
// merge can distinguish "confirmed gone" from "source absent".
type Observation struct {
	Key          Key               `json:"key"`
	Models       []Model           `json:"models"`
	RawModels    []json.RawMessage `json:"raw_models,omitempty"`
	ConfirmedAt  time.Time         `json:"confirmed_at"`
	CheckedAt    time.Time         `json:"checked_at"`
	LastModified time.Time         `json:"last_modified,omitempty"`
	ETag         string            `json:"etag,omitempty"`
	Unavailable  bool              `json:"unavailable,omitempty"`
}

func cloneModel(m Model) Model {
	m.Raw = append(json.RawMessage(nil), m.Raw...)
	m.Input.Data = append([]string(nil), m.Input.Data...)
	m.ReasoningConfig.Data.Efforts = append([]string(nil), m.ReasoningConfig.Data.Efforts...)
	return m
}

func cloneObservation(obs Observation) Observation {
	models := make([]Model, len(obs.Models))
	for i, model := range obs.Models {
		models[i] = cloneModel(model)
	}
	obs.Models = models
	rawModels := make([]json.RawMessage, len(obs.RawModels))
	for i, raw := range obs.RawModels {
		rawModels[i] = append(json.RawMessage(nil), raw...)
	}
	obs.RawModels = rawModels
	return obs
}
