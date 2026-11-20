package core

import (
	"context"
	"errors"
	"testing"
)

func TestStreamObjectResult_Object(t *testing.T) {
	stream := func(yield func(*ObjectStreamPart, error) bool) {
		yield(&ObjectStreamPart{Type: ObjectStreamPartTypeObject, Object: map[string]any{"name": "Alice", "age": 30.0}}, nil)
		yield(&ObjectStreamPart{Type: ObjectStreamPartTypeObject, Object: map[string]any{"name": "Alice", "age": 30.0}}, nil) // duplicate
		yield(&ObjectStreamPart{Type: ObjectStreamPartTypeFinish, FinishReason: "stop", Usage: &Usage{TotalTokens: 10}}, nil)
	}

	type Person struct {
		Name string `json:"name"`
		Age  int    `json:"age"`
	}

	result := NewStreamObjectResult[Person](context.Background(), stream)
	obj, err := result.Object()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if obj.Object.Name != "Alice" {
		t.Errorf("name: got %q, want Alice", obj.Object.Name)
	}
	if obj.Object.Age != 30 {
		t.Errorf("age: got %d, want 30", obj.Object.Age)
	}
	if obj.FinishReason != "stop" {
		t.Errorf("finish reason: got %q, want stop", obj.FinishReason)
	}
	if obj.Usage.TotalTokens != 10 {
		t.Errorf("usage: got %d, want 10", obj.Usage.TotalTokens)
	}
}

func TestStreamObjectResult_PartialObjectStream(t *testing.T) {
	stream := func(yield func(*ObjectStreamPart, error) bool) {
		yield(&ObjectStreamPart{Type: ObjectStreamPartTypeObject, Object: map[string]any{"name": "A"}}, nil)
		yield(&ObjectStreamPart{Type: ObjectStreamPartTypeObject, Object: map[string]any{"name": "A", "age": 1.0}}, nil)
		yield(&ObjectStreamPart{Type: ObjectStreamPartTypeObject, Object: map[string]any{"name": "A", "age": 1.0}}, nil) // dup
		yield(&ObjectStreamPart{Type: ObjectStreamPartTypeFinish, FinishReason: "stop"}, nil)
	}

	type Person struct {
		Name string `json:"name"`
		Age  int    `json:"age"`
	}

	result := NewStreamObjectResult[Person](context.Background(), stream)
	var objects []Person
	for p := range result.PartialObjectStream() {
		objects = append(objects, p)
	}

	if len(objects) != 2 {
		t.Fatalf("objects: got %d, want 2", len(objects))
	}
	if objects[0].Name != "A" || objects[0].Age != 0 {
		t.Errorf("first object: got %+v", objects[0])
	}
	if objects[1].Name != "A" || objects[1].Age != 1 {
		t.Errorf("second object: got %+v", objects[1])
	}
}

func TestStreamObjectResult_TextStream(t *testing.T) {
	stream := func(yield func(*ObjectStreamPart, error) bool) {
		yield(&ObjectStreamPart{Type: ObjectStreamPartTypeTextDelta, TextDelta: "Hello"}, nil)
		yield(&ObjectStreamPart{Type: ObjectStreamPartTypeTextDelta, TextDelta: " World"}, nil)
		yield(&ObjectStreamPart{Type: ObjectStreamPartTypeFinish, FinishReason: "stop"}, nil)
	}

	result := NewStreamObjectResult[map[string]any](context.Background(), stream)
	var text string
	for delta := range result.TextStream() {
		text += delta
	}
	if text != "Hello World" {
		t.Errorf("text: got %q, want 'Hello World'", text)
	}
}

// fakeLanguageModel is a LanguageModel stub for testing the typed object
// entry points. Unused methods return nil or zero values.
type fakeLanguageModel struct {
	generateObjectResp *ObjectResponse
	generateObjectErr  error
	streamObjectResp   ObjectStreamResponse
	streamObjectErr    error
}

func (f *fakeLanguageModel) Generate(ctx context.Context, req *Request) (*Response, error) {
	return nil, nil
}

func (f *fakeLanguageModel) Stream(ctx context.Context, req *Request) (StreamResponse, error) {
	return nil, nil
}

func (f *fakeLanguageModel) GenerateObject(ctx context.Context, req *ObjectRequest) (*ObjectResponse, error) {
	return f.generateObjectResp, f.generateObjectErr
}

func (f *fakeLanguageModel) StreamObject(ctx context.Context, req *ObjectRequest) (ObjectStreamResponse, error) {
	return f.streamObjectResp, f.streamObjectErr
}

func (f *fakeLanguageModel) Provider() string { return "fake" }

func (f *fakeLanguageModel) Model() string { return "fake-model" }

type typedPerson struct {
	Name string `json:"name"`
	Age  int    `json:"age"`
}

func TestGenerateTypedObject(t *testing.T) {
	warnings := []CallWarning{
		{Type: CallWarningTypeUnsupportedSetting, Setting: "temperature", Message: "ignored"},
	}
	m := &fakeLanguageModel{
		generateObjectResp: &ObjectResponse{
			Object:       map[string]any{"name": "Alice", "age": 30.0},
			RawText:      `{"name":"Alice","age":30}`,
			FinishReason: "stop",
			Usage:        Usage{PromptTokens: 5, CompletionTokens: 5, TotalTokens: 10},
			Model:        "fake-model",
			Warnings:     warnings,
		},
	}

	result, err := GenerateTypedObject[typedPerson](context.Background(), m, &ObjectRequest{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Object.Name != "Alice" {
		t.Errorf("name: got %q, want Alice", result.Object.Name)
	}
	if result.Object.Age != 30 {
		t.Errorf("age: got %d, want 30", result.Object.Age)
	}
	if result.RawText != `{"name":"Alice","age":30}` {
		t.Errorf("raw text: got %q", result.RawText)
	}
	if result.FinishReason != "stop" {
		t.Errorf("finish reason: got %q, want stop", result.FinishReason)
	}
	if result.Usage.TotalTokens != 10 || result.Usage.PromptTokens != 5 || result.Usage.CompletionTokens != 5 {
		t.Errorf("usage: got %+v", result.Usage)
	}
	if result.Model != "fake-model" {
		t.Errorf("model: got %q, want fake-model", result.Model)
	}
	if len(result.Warnings) != 1 || result.Warnings[0].Setting != "temperature" {
		t.Errorf("warnings: got %+v", result.Warnings)
	}
}

func TestGenerateTypedObject_ErrorPassthrough(t *testing.T) {
	sentinel := errors.New("provider boom")
	m := &fakeLanguageModel{generateObjectErr: sentinel}

	_, err := GenerateTypedObject[typedPerson](context.Background(), m, &ObjectRequest{})
	if !errors.Is(err, sentinel) {
		t.Fatalf("error: got %v, want %v", err, sentinel)
	}
}

func TestGenerateTypedObject_UnmarshalError(t *testing.T) {
	m := &fakeLanguageModel{
		generateObjectResp: &ObjectResponse{
			Object: map[string]any{"age": "not-a-number"},
		},
	}

	_, err := GenerateTypedObject[typedPerson](context.Background(), m, &ObjectRequest{})
	if err == nil {
		t.Fatalf("expected unmarshal error, got nil")
	}
}

func TestStreamTypedObject(t *testing.T) {
	m := &fakeLanguageModel{
		streamObjectResp: func(yield func(*ObjectStreamPart, error) bool) {
			yield(&ObjectStreamPart{Type: ObjectStreamPartTypeObject, Object: map[string]any{"name": "Bob", "age": 42.0}}, nil)
			yield(&ObjectStreamPart{Type: ObjectStreamPartTypeFinish, FinishReason: "stop", Usage: &Usage{TotalTokens: 7}}, nil)
		},
	}

	result, err := StreamTypedObject[typedPerson](context.Background(), m, &ObjectRequest{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	obj, err := result.Object()
	if err != nil {
		t.Fatalf("unexpected error from Object(): %v", err)
	}
	if obj.Object.Name != "Bob" {
		t.Errorf("name: got %q, want Bob", obj.Object.Name)
	}
	if obj.Object.Age != 42 {
		t.Errorf("age: got %d, want 42", obj.Object.Age)
	}
	if obj.FinishReason != "stop" {
		t.Errorf("finish reason: got %q, want stop", obj.FinishReason)
	}
	if obj.Usage.TotalTokens != 7 {
		t.Errorf("usage: got %d, want 7", obj.Usage.TotalTokens)
	}
}

func TestStreamTypedObject_ErrorPassthrough(t *testing.T) {
	sentinel := errors.New("stream boom")
	m := &fakeLanguageModel{streamObjectErr: sentinel}

	_, err := StreamTypedObject[typedPerson](context.Background(), m, &ObjectRequest{})
	if !errors.Is(err, sentinel) {
		t.Fatalf("error: got %v, want %v", err, sentinel)
	}
}
