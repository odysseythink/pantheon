// comfyui_test.go exercises the provider against a mock ComfyUI server:
// endpoint contract (/prompt /history /upload/image /view), template
// rendering, and the three semantic capabilities end to end.
package comfyui

import (
	"context"
	"encoding/base64"
	"encoding/json"
	fsx "io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// mockServer simulates ComfyUI and records what the client actually sent.
type mockServer struct {
	srv *httptest.Server

	mu           sync.Mutex
	uploadNames  []string
	uploadForms  map[string]string // filename -> raw content
	workflow     map[string]any
	historyPolls int
	failWith     string
	outputsJSON  string // completed-history outputs payload
}

func newMockServer(t *testing.T) *mockServer {
	t.Helper()
	m := &mockServer{uploadForms: map[string]string{}}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/upload/image":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("parse upload: %v", err)
				http.Error(w, err.Error(), 400)
				return
			}
			file, header, err := r.FormFile("image")
			if err != nil {
				t.Errorf("form file: %v", err)
				http.Error(w, err.Error(), 400)
				return
			}
			defer file.Close()
			var sb strings.Builder
			buf := make([]byte, 4096)
			for {
				n, err := file.Read(buf)
				sb.Write(buf[:n])
				if err != nil {
					break
				}
			}
			m.uploadNames = append(m.uploadNames, header.Filename)
			m.uploadForms[header.Filename] = sb.String()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"uploaded.png"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/prompt":
			var body struct {
				Prompt map[string]any `json:"prompt"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode /prompt: %v", err)
			}
			m.workflow = body.Prompt
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"prompt_id":"pid-1"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/history/pid-1":
			m.historyPolls++
			w.Header().Set("Content-Type", "application/json")
			if m.failWith != "" {
				msg, _ := json.Marshal(m.failWith)
				_, _ = w.Write([]byte(`{"pid-1":{"status":{"status_str":"error","messages":[["execution_error",{"exception_message":` + string(msg) + `}]]}}}`))
				return
			}
			if m.historyPolls < 2 {
				_, _ = w.Write([]byte(`{}`))
				return
			}
			_, _ = w.Write([]byte(`{"pid-1":{"status":{"status_str":"success"},"outputs":` + m.outputsJSON + `}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/view":
			q := r.URL.Query()
			if q.Get("type") != "output" {
				t.Errorf("expected type=output, got %q", q.Get("type"))
			}
			if sub := q.Get("subfolder"); sub != "" && !strings.Contains(m.outputsJSON, sub) {
				t.Errorf("unexpected subfolder %q", sub)
			}
			_, _ = w.Write([]byte("fake-output-bytes"))
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func testClient(m *mockServer) *Client {
	return New(m.srv.URL, WithPolling(time.Millisecond, 10))
}

func dataURL(content string) string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(content))
}

const imageOutputs = `{"9":{"images":[{"filename":"out_00001_.png","subfolder":"jellyfish/character","type":"output"}]}}`
const videoOutputs = `{"12":{"gifs":[{"filename":"video_00001_.mp4","subfolder":"jellyfish/video","type":"output"}]}}`

func TestNormalizeModelSlug(t *testing.T) {
	for in, want := range map[string]string{
		"NoctQA V1":      "noctqa",
		"noctqa-v1.1":    "noctqa",
		"MiniMax H3":     "minimax_h3",
		"comfyui-noctqa": "comfyui-noctqa",
		"":               "default",
		"  _- v2_- ":     "default",
	} {
		if got := NormalizeModelSlug(in); got != want {
			t.Errorf("NormalizeModelSlug(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestDeriveVideoLength(t *testing.T) {
	if got := DeriveVideoLength(4); got != 102 { // 96 frames -> 17-grid
		t.Fatalf("4s length=%d, want 102", got)
	}
	if got := DeriveVideoLength(0); got != 136 { // default 5s = 120 -> 136
		t.Fatalf("default length=%d, want 136", got)
	}
}

func TestGenerateImageEndToEnd(t *testing.T) {
	m := newMockServer(t)
	m.outputsJSON = imageOutputs
	c := testClient(m)

	got, err := c.GenerateImage(context.Background(), Templates{},
		ImageRequest{Model: "NoctQA V1", Prompt: "a cat", Ratio: "1:1", Seed: 42,
			ReferenceDataURLs: []string{dataURL("ref-a"), dataURL("ref-b")}})
	if err != nil {
		t.Fatalf("generate image: %v", err)
	}
	if string(got) != "fake-output-bytes" {
		t.Fatalf("unexpected output %q", got)
	}
	if len(m.uploadNames) != 2 || m.uploadNames[0] != "ref_0.png" || m.uploadNames[1] != "ref_1.png" {
		t.Fatalf("upload names=%v", m.uploadNames)
	}
	encoder, ok := m.workflow["4"].(map[string]any)
	if !ok {
		t.Fatalf("node 4 missing: %v", m.workflow)
	}
	inputs, _ := encoder["inputs"].(map[string]any)
	if inputs["prompt"] != "a cat" {
		t.Fatalf("prompt=%v", inputs["prompt"])
	}
}

func TestGenerateVideoEndToEnd(t *testing.T) {
	m := newMockServer(t)
	m.outputsJSON = videoOutputs
	c := testClient(m)

	out, err := c.GenerateVideo(context.Background(), Templates{},
		VideoRequest{Model: "MiniMax H3", Prompt: "a cat walks", Ratio: "16:9", Seconds: 4,
			FrameDataURLs: []string{dataURL("first"), dataURL("last")}, Seed: 7})
	if err != nil {
		t.Fatalf("generate video: %v", err)
	}
	if out.Filename != "video_00001_.mp4" || out.Subfolder != "jellyfish/video" {
		t.Fatalf("output=%+v", out)
	}
	url := c.ViewURL(out)
	if !strings.Contains(url, "filename=video_00001_.mp4") || !strings.Contains(url, "subfolder=jellyfish%2Fvideo") {
		t.Fatalf("view url=%q", url)
	}
	// 帧必须分名上传，否则尾帧覆盖首帧。
	if len(m.uploadNames) != 2 || m.uploadNames[0] != "video_frame_first.png" || m.uploadNames[1] != "video_frame_last.png" {
		t.Fatalf("upload names=%v, want distinct first/last", m.uploadNames)
	}
	news, _ := m.workflow["8"].(map[string]any)
	inputs, _ := news["inputs"].(map[string]any)
	if inputs["width"] != float64(1344) || inputs["height"] != float64(768) || inputs["length"] != float64(102) {
		t.Fatalf("dimensions/length=%v", inputs)
	}
}

func TestGenerateVideoRequiresReferences(t *testing.T) {
	c := testClient(newMockServer(t))
	if _, err := c.GenerateVideo(context.Background(), Templates{},
		VideoRequest{Model: "MiniMax H3", Prompt: "x", Ratio: "9:16"}); err == nil {
		t.Fatal("expected error for missing frames/refs")
	}
}

func TestExecutionErrorSurfaces(t *testing.T) {
	m := newMockServer(t)
	m.failWith = "VRAM out of memory"
	c := testClient(m)
	_, err := c.GenerateImage(context.Background(), Templates{},
		ImageRequest{Model: "NoctQA V1", Prompt: "x", Ratio: "1:1"})
	if err == nil || !strings.Contains(err.Error(), "VRAM out of memory") {
		t.Fatalf("err=%v, want execution message", err)
	}
}

func TestRemoveBackgroundEndToEnd(t *testing.T) {
	m := newMockServer(t)
	m.outputsJSON = imageOutputs
	c := testClient(m)

	got, err := c.RemoveBackground(context.Background(), Templates{},
		MattingRequest{ImageDataURL: dataURL("photo"), CutoutModel: "birefnet.safetensors"})
	if err != nil {
		t.Fatalf("remove background: %v", err)
	}
	if string(got) != "fake-output-bytes" {
		t.Fatalf("unexpected output %q", got)
	}
	node2, _ := m.workflow["2"].(map[string]any)
	inputs, _ := node2["inputs"].(map[string]any)
	if inputs["bg_removal_name"] != "birefnet.safetensors" {
		t.Fatalf("cutout model=%v", inputs["bg_removal_name"])
	}
}

func TestRenderWorkflowJSONSemantics(t *testing.T) {
	wf, err := RenderWorkflow(`{"a":{"text":{{PROMPT}}},"b":{"seed":{{SEED}}}}`,
		map[string]any{"PROMPT": "he said \"hi\"", "SEED": 12345})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if wf["a"].(map[string]any)["text"] != `he said "hi"` || wf["b"].(map[string]any)["seed"] != float64(12345) {
		t.Fatalf("rendered=%v", wf)
	}
}

func TestFindOutputPrefersVideo(t *testing.T) {
	outputs := map[string]any{
		"9":  map[string]any{"images": []any{map[string]any{"filename": "frame.png"}}},
		"12": map[string]any{"gifs": []any{map[string]any{"filename": "v.mp4", "subfolder": "jellyfish/video"}}},
	}
	f, err := FindOutput(outputs)
	if err != nil || f.Filename != "v.mp4" {
		t.Fatalf("got %+v err=%v, want video first", f, err)
	}
	if _, err := FindOutput(map[string]any{}); err == nil {
		t.Fatal("expected error on empty outputs")
	}
}

func TestBuiltinTemplatesExist(t *testing.T) {
	fs := BuiltinTemplates()
	for _, name := range []string{"noctqa_t2i.json", "noctqa_i2i.json", "minimax_h3_i2v.json", "minimax_h3_r2v.json", "matting.json"} {
		if _, err := fsx.ReadFile(fs, name); err != nil {
			t.Errorf("missing builtin template %s: %v", name, err)
		}
	}
}

// TestR2VTemplateUsesAutogrowDottedKeys locks the API shape for MiniMax H3
// reference images. ComfyUI's COMFY_AUTOGROW_V3 input must be addressed with
// flat dotted keys ("ref_images.ref_image_0"): bare "ref_image_0" makes the
// node's execute() fail with "unexpected keyword argument", while a nested
// dict is silently ignored and feeds no reference image to the model.
func TestR2VTemplateUsesAutogrowDottedKeys(t *testing.T) {
	text, err := (Templates{}).LoadVideoTemplate("minimax_h3", "r2v")
	if err != nil {
		t.Fatalf("load r2v template: %v", err)
	}
	workflow, err := RenderWorkflow(text, map[string]any{
		"PROMPT": "test", "NEGATIVE": "", "WIDTH": 1344, "HEIGHT": 768,
		"LENGTH": 124, "SEED": 1,
		"REF_IMAGE_0": "a.png", "REF_IMAGE_1": "a.png", "REF_IMAGE_2": "a.png",
	})
	if err != nil {
		t.Fatalf("render r2v template: %v", err)
	}
	node, ok := workflow["10"].(map[string]any)
	if !ok {
		t.Fatalf("node 10 missing: %v", workflow)
	}
	inputs, _ := node["inputs"].(map[string]any)
	if _, ok := inputs["ref_images.ref_image_0"]; !ok {
		t.Fatalf("missing dotted autogrow key ref_images.ref_image_0: %v", inputs)
	}
	if _, ok := inputs["ref_image_0"]; ok {
		t.Fatalf("bare ref_image_0 must not be sent (unexpected keyword argument): %v", inputs)
	}
}
