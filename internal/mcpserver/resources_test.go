package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/leonardodslourenco/arduino-mcp/internal/service"
)

type stubUIProvider struct {
	html   string
	source string
}

func (s stubUIProvider) ReadWorkbenchHTML(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return s.html, nil
}
func (s stubUIProvider) Size() int      { return len(s.html) }
func (s stubUIProvider) Source() string { return s.source }

func connectTestSession(t *testing.T, svc Service, opts Options) (*mcp.ClientSession, func()) {
	t.Helper()
	srv, err := New(svc, opts)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)

	serverDone := make(chan error, 1)
	go func() {
		serverDone <- srv.Run(ctx, &mcp.IOTransport{Reader: c2sR, Writer: s2cW})
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "sep1865-test", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, nil)
	if err != nil {
		cancel()
		_ = c2sW.Close()
		_ = s2cR.Close()
		t.Fatalf("client.Connect() error = %v", err)
	}

	cleanup := func() {
		_ = session.Close()
		_ = c2sW.Close()
		select {
		case <-serverDone:
		case <-time.After(5 * time.Second):
			t.Error("server did not shut down cleanly")
		}
		cancel()
	}
	return session, cleanup
}

func TestServer_WorkbenchResourceSEP1865(t *testing.T) {
	const customHTML = "<!doctype html><html><body>hello-workbench</body></html>"
	session, cleanup := connectTestSession(t, &fakeService{}, Options{
		UIProvider: stubUIProvider{html: customHTML, source: "override"},
	})
	defer cleanup()

	ctx := context.Background()

	// 1. resources/list exposes ui://arduino-mcp/workbench.html with strict CSP & prefersBorder: false.
	listRes, err := session.ListResources(ctx, nil)
	if err != nil {
		t.Fatalf("ListResources() error = %v", err)
	}
	if len(listRes.Resources) != 1 {
		t.Fatalf("len(Resources) = %d, want 1", len(listRes.Resources))
	}
	r := listRes.Resources[0]
	if r.URI != WorkbenchResourceURI {
		t.Errorf("URI = %q, want %q", r.URI, WorkbenchResourceURI)
	}
	if r.Name != "arduino-workbench" || r.Title != "Arduino Workbench" {
		t.Errorf("Name/Title = %q/%q, want arduino-workbench/Arduino Workbench", r.Name, r.Title)
	}
	if r.MIMEType != "text/html;profile=mcp-app" {
		t.Errorf("MIMEType = %q, want text/html;profile=mcp-app", r.MIMEType)
	}
	assertStrictResourceMeta(t, r.Meta)

	// 2. resources/read returns HTML and matching MIME type + _meta.
	readRes, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: WorkbenchResourceURI})
	if err != nil {
		t.Fatalf("ReadResource(workbench) error = %v", err)
	}
	if len(readRes.Contents) != 1 {
		t.Fatalf("len(Contents) = %d, want 1", len(readRes.Contents))
	}
	c := readRes.Contents[0]
	if c.URI != WorkbenchResourceURI || c.MIMEType != "text/html;profile=mcp-app" || c.Text != customHTML {
		t.Fatalf("unexpected ReadResource content: %+v", c)
	}
	assertStrictResourceMeta(t, c.Meta)

	// 3. Unknown URI returns ResourceNotFoundError (-32602).
	if _, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: "ui://arduino-mcp/does-not-exist.html"}); err == nil {
		t.Fatal("expected error reading unknown resource URI")
	} else if !strings.Contains(strings.ToLower(err.Error()), "not found") && !strings.Contains(err.Error(), "-32602") {
		t.Fatalf("expected ResourceNotFoundError, got: %v", err)
	}
}

func assertStrictResourceMeta(t *testing.T, meta mcp.Meta) {
	t.Helper()
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("marshal resource _meta: %v", err)
	}
	var parsed struct {
		UI struct {
			PrefersBorder *bool `json:"prefersBorder"`
			CSP           struct {
				ConnectDomains  []string `json:"connectDomains"`
				ResourceDomains []string `json:"resourceDomains"`
				FrameDomains    []string `json:"frameDomains"`
				BaseURIDomains  []string `json:"baseUriDomains"`
			} `json:"csp"`
		} `json:"ui"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal resource _meta %s: %v", string(raw), err)
	}
	if parsed.UI.PrefersBorder == nil || *parsed.UI.PrefersBorder {
		t.Fatalf("expected _meta.ui.prefersBorder=false, got %s", string(raw))
	}
	for name, list := range map[string][]string{
		"connectDomains":  parsed.UI.CSP.ConnectDomains,
		"resourceDomains": parsed.UI.CSP.ResourceDomains,
		"frameDomains":    parsed.UI.CSP.FrameDomains,
		"baseUriDomains":  parsed.UI.CSP.BaseURIDomains,
	} {
		if list == nil || len(list) != 0 {
			t.Fatalf("expected _meta.ui.csp.%s to be empty array [], got %#v (%s)", name, list, string(raw))
		}
	}
}

func TestServer_WorkbenchToolMetaEntrypointsAndZeroArgCall(t *testing.T) {
	var snapCalled bool
	svc := &fakeService{
		wbSnapFn: func(_ context.Context, in service.WorkbenchSnapshotInput) (*service.WorkbenchSnapshotOutput, error) {
			snapCalled = true
			return &service.WorkbenchSnapshotOutput{
				Demo:     false,
				Warnings: []string{"test\u202Ewarn"},
			}, nil
		},
		wbDemoFn: func(_ context.Context) (*service.WorkbenchSnapshotOutput, error) {
			return &service.WorkbenchSnapshotOutput{Demo: true}, nil
		},
	}

	session, cleanup := connectTestSession(t, svc, Options{})
	defer cleanup()

	ctx := context.Background()
	listRes, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools() error = %v", err)
	}

	byName := make(map[string]*mcp.Tool, len(listRes.Tools))
	for _, tool := range listRes.Tools {
		byName[tool.Name] = tool
	}

	// All 6 UI-linked tools must advertise _meta.ui.resourceUri.
	uiLinked := []string{
		"open_workbench",
		"workbench_refresh",
		"workbench_demo_data",
		"doctor_environment_check",
		"memory_report",
		"crash_decode",
	}
	for _, name := range uiLinked {
		tool, ok := byName[name]
		if !ok {
			t.Fatalf("missing tool %q", name)
		}
		uiMap, ok := asMetaMap(tool.Meta)["ui"].(map[string]any)
		if !ok {
			t.Fatalf("tool %q missing _meta.ui object: %#v", name, tool.Meta)
		}
		if uri, _ := uiMap["resourceUri"].(string); uri != WorkbenchResourceURI {
			t.Fatalf("tool %q _meta.ui.resourceUri = %q, want %q", name, uri, WorkbenchResourceURI)
		}
	}

	// App-only visibility on workbench_refresh and workbench_demo_data.
	for _, name := range []string{"workbench_refresh", "workbench_demo_data"} {
		uiMap := asMetaMap(byName[name].Meta)["ui"].(map[string]any)
		vis := toStringSlice(uiMap["visibility"])
		if !reflect.DeepEqual(vis, []string{"app"}) {
			t.Fatalf("tool %q _meta.ui.visibility = %#v, want [\"app\"]", name, uiMap["visibility"])
		}
	}

	// Exact Antigravity entrypoints on open_workbench.
	openMeta := asMetaMap(byName["open_workbench"].Meta)
	agUI, ok := openMeta["com.google.antigravity/ui"].(map[string]any)
	if !ok {
		t.Fatalf("open_workbench missing com.google.antigravity/ui: %#v", openMeta)
	}
	rawEP, err := json.Marshal(agUI["entrypoints"])
	if err != nil {
		t.Fatal(err)
	}
	var entrypoints []map[string]any
	if err := json.Unmarshal(rawEP, &entrypoints); err != nil {
		t.Fatalf("unmarshal entrypoints: %v", err)
	}
	wantEP := []map[string]any{
		{"type": "aux_pane", "title": "Arduino Workbench", "hideFloatingComposer": false},
		{"type": "global", "title": "Arduino Workbench"},
	}
	if !reflect.DeepEqual(entrypoints, wantEP) {
		t.Fatalf("open_workbench entrypoints = %#v, want %#v", entrypoints, wantEP)
	}

	// Lean tools must NOT carry _meta.ui.
	for _, lean := range []string{"board_list", "serial_diagnose"} {
		if _, hasUI := asMetaMap(byName[lean].Meta)["ui"]; hasUI {
			t.Fatalf("tool %q must NOT have _meta.ui, got %#v", lean, byName[lean].Meta)
		}
	}

	// Zero-arg open_workbench({}) call succeeds with dual-channel framing.
	callRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_workbench",
		Arguments: map[string]any{},
	})
	if err != nil || callRes.IsError {
		t.Fatalf("open_workbench({}) failed: res=%+v err=%v", callRes, err)
	}
	if !snapCalled {
		t.Fatal("expected open_workbench to call WorkbenchSnapshot")
	}
	text := callRes.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "<untrusted_tool_output_") || strings.ContainsRune(text, '\u202E') {
		t.Fatalf("open_workbench Content[0] not properly framed/BiDi-stripped: %q", text)
	}
	scRaw, err := json.Marshal(callRes.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var sc service.WorkbenchSnapshotOutput
	if err := json.Unmarshal(scRaw, &sc); err != nil {
		t.Fatalf("StructuredContent invalid: %v", err)
	}
	if len(sc.Warnings) != 1 || sc.Warnings[0] != "test\u202Ewarn" {
		t.Fatalf("StructuredContent should preserve raw unmodified data, got %#v", sc.Warnings)
	}
}

func asMetaMap(m mcp.Meta) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return map[string]any{}
	}
	return out
}

func toStringSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
