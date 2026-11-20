package core

import "context"

// GenerateTypedObject calls GenerateObject on the model and unmarshals the
// resulting object into T. Use it when you want a typed struct instead of
// hand-marshalling resp.Object with json.Marshal/json.Unmarshal at every
// call site. RawText, Usage, FinishReason, Model, and Warnings are copied
// from the underlying ObjectResponse. It returns the provider error
// unchanged if the generation call fails, or an unmarshal error if the
// response object does not fit T.
func GenerateTypedObject[T any](ctx context.Context, m LanguageModel, req *ObjectRequest) (*ObjectResult[T], error) {
	resp, err := m.GenerateObject(ctx, req)
	if err != nil {
		return nil, err
	}
	var obj T
	if err := unmarshalObjectPart(resp.Object, &obj); err != nil {
		return nil, err
	}
	return &ObjectResult[T]{
		Object:       obj,
		RawText:      resp.RawText,
		Usage:        resp.Usage,
		FinishReason: resp.FinishReason,
		Model:        resp.Model,
		Warnings:     resp.Warnings,
	}, nil
}
