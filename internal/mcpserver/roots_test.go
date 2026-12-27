package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
	"github.com/leonardodslourenco/arduino-mcp/internal/service"
)

func dirToFileURI(t *testing.T, dir string) string {
	t.Helper()
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	slash := filepath.ToSlash(abs)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	// Encode spaces so file URI is RFC-compliant if temp path contains spaces.
	slash = strings.ReplaceAll(slash, " ", "%20")
	return "file://" + slash
}

func connectTestPair(t *testing.T, srv *Server, clientOpts *mcp.ClientOptions) (context.Context, context.CancelFunc, *mcp.ClientSession, <-chan error) {
	t.Helper()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)

	serverDone := make(chan error, 1)
	go func() {
		serverDone <- srv.Run(ctx, &mcp.IOTransport{Reader: c2sR, Writer: s2cW})
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "roots-test-client", Version: "1.0.0"}, clientOpts)
	// Server-initiated ListRoots requires a pre-2026-07-28 protocol version in go-sdk v1.9.1.
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, &mcp.ClientSessionOptions{
		ProtocolVersion: "2025-11-25",
	})
	if err != nil {
		cancel()
		_ = c2sW.Close()
		_ = s2cR.Close()
		t.Fatalf("client.Connect() error = %v", err)
	}

	t.Cleanup(func() {
		_ = session.Close()
		_ = c2sW.Close()
		select {
		case <-serverDone:
		case <-time.After(5 * time.Second):
			t.Errorf("server did not shut down cleanly")
		}
		cancel()
	})

	return ctx, cancel, session, serverDone
}

func callEnvCheck(t *testing.T, ctx context.Context, session *mcp.ClientSession) service.EnvironmentCheckOutput {
	t.Helper()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "doctor_environment_check",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("CallTool(doctor_environment_check) error = %v", err)
	}
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("expected success result, got %+v", res)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected TextContent, got %T", res.Content[0])
	}
	var out service.EnvironmentCheckOutput
	if err := json.Unmarshal([]byte(tc.Text), &out); err != nil {
		t.Fatalf("unmarshal EnvironmentCheckOutput failed: %v (raw=%s)", err, tc.Text)
	}
	return out
}

func TestServer_MCPRootsSyncAndDynamicUpdates(t *testing.T) {
	cwd := t.TempDir()
	r1 := t.TempDir()
	r2 := t.TempDir()

	wsSet, err := fsguard.NewWorkspaceSet([]string{cwd}, fsguard.WorkspaceSourceCWD, false)
	if err != nil {
		t.Fatal(err)
	}
	svc := &fakeService{
		envFn: func(context.Context, service.EnvironmentCheckInput) (*service.EnvironmentCheckOutput, error) {
			return &service.EnvironmentCheckOutput{
				OK:              true,
				CLIBinary:       "arduino-cli",
				WorkspaceRoot:   wsSet.Root(),
				WorkspaceRoots:  wsSet.Roots(),
				WorkspaceSource: string(wsSet.Source()),
			}, nil
		},
	}
	srv, err := New(svc, Options{WorkspaceRoots: wsSet})
	if err != nil {
		t.Fatal(err)
	}

	ctx, _, session, _ := connectTestPair(t, srv, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{
			RootsV2: &mcp.RootCapabilities{ListChanged: true},
		},
	})

	// Test raw client AddRoots right before/after connect.
	// Wait: add r1 after connect and ensure dynamic roots/list_changed updates workspace_roots!
	_ = r1
	client := mcp.NewClient(&mcp.Implementation{Name: "roots-init-client", Version: "1.0.0"}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{
			RootsV2: &mcp.RootCapabilities{ListChanged: true},
		},
	})
	client.AddRoots(&mcp.Root{URI: dirToFileURI(t, r1), Name: "r1"})

	// Re-run with a pre-populated client on a fresh server to test initial sync on initialized notification.
	wsSet2, err := fsguard.NewWorkspaceSet([]string{cwd}, fsguard.WorkspaceSourceCWD, false)
	if err != nil {
		t.Fatal(err)
	}
	svc2 := &fakeService{
		envFn: func(context.Context, service.EnvironmentCheckInput) (*service.EnvironmentCheckOutput, error) {
			return &service.EnvironmentCheckOutput{
				OK:              true,
				CLIBinary:       "arduino-cli",
				WorkspaceRoot:   wsSet2.Root(),
				WorkspaceRoots:  wsSet2.Roots(),
				WorkspaceSource: string(wsSet2.Source()),
			}, nil
		},
	}
	srv2, err := New(svc2, Options{WorkspaceRoots: wsSet2})
	if err != nil {
		t.Fatal(err)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	serverDone2 := make(chan error, 1)
	go func() {
		serverDone2 <- srv2.Run(ctx, &mcp.IOTransport{Reader: c2sR, Writer: s2cW})
	}()
	sess2, err := client.Connect(ctx, &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, &mcp.ClientSessionOptions{
		ProtocolVersion: "2025-11-25",
	})
	if err != nil {
		_ = c2sW.Close()
		_ = s2cR.Close()
		t.Fatalf("client.Connect(2) failed: %v", err)
	}
	defer func() {
		_ = sess2.Close()
		_ = c2sW.Close()
		select {
		case <-serverDone2:
		case <-time.After(5 * time.Second):
			t.Errorf("srv2 did not shut down cleanly")
		}
	}()

	// Initial tool call must see r1 synced without deadlocking.
	out1 := callEnvCheck(t, ctx, sess2)
	if out1.WorkspaceSource != string(fsguard.WorkspaceSourceMCPRoots) {
		t.Fatalf("initial WorkspaceSource = %q, want mcp_roots", out1.WorkspaceSource)
	}
	wantR1, _ := fsguard.NewWorkspaceGuard(r1)
	if len(out1.WorkspaceRoots) != 1 || out1.WorkspaceRoots[0] != wantR1.Root() {
		t.Fatalf("initial WorkspaceRoots = %v, want [%q]", out1.WorkspaceRoots, wantR1.Root())
	}

	// Dynamic update via AddRoots triggers roots/list_changed and updates active roots to [r1, r2].
	wantR2, _ := fsguard.NewWorkspaceGuard(r2)
	client.AddRoots(
		&mcp.Root{URI: dirToFileURI(t, r1), Name: "r1"},
		&mcp.Root{URI: dirToFileURI(t, r2), Name: "r2"},
	)

	deadline := time.Now().Add(3 * time.Second)
	for {
		out2 := callEnvCheck(t, ctx, sess2)
		if len(out2.WorkspaceRoots) == 2 && out2.WorkspaceRoots[0] == wantR1.Root() && out2.WorkspaceRoots[1] == wantR2.Root() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for dynamic roots update; last=%+v", out2)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Verify initial unpopulated session also stayed alive and responded cleanly.
	_ = callEnvCheck(t, ctx, session)
}

func TestServer_MCPRootsPinnedAndInvalidURIs(t *testing.T) {
	cwd := t.TempDir()
	valid := t.TempDir()
	wantValid, _ := fsguard.NewWorkspaceGuard(valid)

	// 1. Pinned server must ignore client roots completely.
	pinnedSet, err := fsguard.NewWorkspaceSet([]string{cwd}, fsguard.WorkspaceSourceFlag, true)
	if err != nil {
		t.Fatal(err)
	}
	srvPinned, err := New(&fakeService{}, Options{WorkspaceRoots: pinnedSet})
	if err != nil {
		t.Fatal(err)
	}
	clientPinned := mcp.NewClient(&mcp.Implementation{Name: "pinned-client", Version: "1.0.0"}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{RootsV2: &mcp.RootCapabilities{ListChanged: true}},
	})
	clientPinned.AddRoots(&mcp.Root{URI: dirToFileURI(t, valid), Name: "valid"})

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	donePinned := make(chan error, 1)
	go func() {
		donePinned <- srvPinned.Run(ctx, &mcp.IOTransport{Reader: c2sR, Writer: s2cW})
	}()
	sessPinned, err := clientPinned.Connect(ctx, &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, &mcp.ClientSessionOptions{
		ProtocolVersion: "2025-11-25",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = callEnvCheck(t, ctx, sessPinned)
	_ = sessPinned.Close()
	_ = c2sW.Close()
	<-donePinned
	if pinnedSet.Source() != fsguard.WorkspaceSourceFlag || len(pinnedSet.Roots()) != 1 || pinnedSet.Roots()[0] != pinnedSet.Root() {
		t.Fatalf("pinned set changed: source=%q roots=%v", pinnedSet.Source(), pinnedSet.Roots())
	}

	// 2. Unpinned server skips invalid/bare-root/remote/missing URIs and still applies valid root.
	unpinnedSet, err := fsguard.NewWorkspaceSet([]string{cwd}, fsguard.WorkspaceSourceCWD, false)
	if err != nil {
		t.Fatal(err)
	}
	srvUnpinned, err := New(&fakeService{}, Options{WorkspaceRoots: unpinnedSet})
	if err != nil {
		t.Fatal(err)
	}
	missingDir := filepath.Join(valid, "nonexistent-dir")
	clientMixed := mcp.NewClient(&mcp.Implementation{Name: "mixed-client", Version: "1.0.0"}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{RootsV2: &mcp.RootCapabilities{ListChanged: true}},
	})
	clientMixed.AddRoots(
		&mcp.Root{URI: "http://evil.example.com/ws"},
		&mcp.Root{URI: "file:///"},
		&mcp.Root{URI: "file:///C:/"},
		&mcp.Root{URI: dirToFileURI(t, missingDir)},
		&mcp.Root{URI: dirToFileURI(t, valid)},
	)
	c2sR2, c2sW2 := io.Pipe()
	s2cR2, s2cW2 := io.Pipe()
	doneUnpinned := make(chan error, 1)
	go func() {
		doneUnpinned <- srvUnpinned.Run(ctx, &mcp.IOTransport{Reader: c2sR2, Writer: s2cW2})
	}()
	sessMixed, err := clientMixed.Connect(ctx, &mcp.IOTransport{Reader: s2cR2, Writer: c2sW2}, &mcp.ClientSessionOptions{
		ProtocolVersion: "2025-11-25",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = callEnvCheck(t, ctx, sessMixed)
	_ = sessMixed.Close()
	_ = c2sW2.Close()
	<-doneUnpinned
	if unpinnedSet.Source() != fsguard.WorkspaceSourceMCPRoots || len(unpinnedSet.Roots()) != 1 || unpinnedSet.Roots()[0] != wantValid.Root() {
		t.Fatalf("mixed roots result: source=%q roots=%v, want mcp_roots [%q]", unpinnedSet.Source(), unpinnedSet.Roots(), wantValid.Root())
	}
}

func TestServer_MCPRootsCoalescesBursts(t *testing.T) {
	cwd := t.TempDir()
	dirs := make([]string, 5)
	for i := range dirs {
		dirs[i] = t.TempDir()
	}

	wsSet, err := fsguard.NewWorkspaceSet([]string{cwd}, fsguard.WorkspaceSourceCWD, false)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(&fakeService{}, Options{WorkspaceRoots: wsSet})
	if err != nil {
		t.Fatal(err)
	}

	client := mcp.NewClient(&mcp.Implementation{Name: "burst-client", Version: "1.0.0"}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{RootsV2: &mcp.RootCapabilities{ListChanged: true}},
	})
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- srv.Run(ctx, &mcp.IOTransport{Reader: c2sR, Writer: s2cW})
	}()
	sess, err := client.Connect(ctx, &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, &mcp.ClientSessionOptions{
		ProtocolVersion: "2025-11-25",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = sess.Close()
		_ = c2sW.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("server did not shut down cleanly")
		}
	}()

	// Trigger rapid burst of roots/list_changed notifications ending with dirs[4] alone.
	for i := 0; i < len(dirs)-1; i++ {
		client.AddRoots(&mcp.Root{URI: dirToFileURI(t, dirs[i])})
	}
	// Replace roots with the final single dir by removing previous ones.
	prevURIs := make([]string, 0, len(dirs)-1)
	for i := 0; i < len(dirs)-1; i++ {
		prevURIs = append(prevURIs, dirToFileURI(t, dirs[i]))
	}
	client.AddRoots(&mcp.Root{URI: dirToFileURI(t, dirs[len(dirs)-1])})
	client.RemoveRoots(prevURIs...)

	wantFinal, _ := fsguard.NewWorkspaceGuard(dirs[len(dirs)-1])
	deadline := time.Now().Add(3 * time.Second)
	for {
		roots := wsSet.Roots()
		if len(roots) == 1 && roots[0] == wantFinal.Root() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("coalesced burst did not settle to final root %q; got %v", wantFinal.Root(), roots)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestServer_MCPRootsRawJSONCapabilitiesAndShutdownCancel(t *testing.T) {
	cwd := t.TempDir()
	r1 := t.TempDir()
	wantR1, _ := fsguard.NewWorkspaceGuard(r1)

	wsSet, err := fsguard.NewWorkspaceSet([]string{cwd}, fsguard.WorkspaceSourceCWD, false)
	if err != nil {
		t.Fatal(err)
	}
	var shutdownCalled atomic.Bool
	srv, err := New(&fakeService{}, Options{
		WorkspaceRoots: wsSet,
		OnShutdown: func(context.Context) error {
			shutdownCalled.Store(true)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.Run(ctx, &mcp.IOTransport{Reader: c2sR, Writer: s2cW})
	}()

	// Raw JSON-RPC handshake verifying "capabilities":{"roots":{"listChanged":true}} sets RootsV2.
	var mu sync.Mutex
	dec := json.NewDecoder(s2cR)
	writeMsg := func(v any) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		_, err = io.WriteString(c2sW, string(b)+"\n")
		mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	}

	writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-11-25",
			"capabilities":    map[string]any{"roots": map[string]any{"listChanged": true}},
			"clientInfo":      map[string]any{"name": "raw-json", "version": "1.0.0"},
		},
	})

	// Read initialize response.
	var msg map[string]any
	if err := dec.Decode(&msg); err != nil {
		t.Fatalf("decode init response: %v", err)
	}

	// Send initialized notification -> server will asynchronously send roots/list.
	writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	})

	// Wait for roots/list request from server.
	var req map[string]any
	if err := dec.Decode(&req); err != nil {
		t.Fatalf("decode roots/list request: %v", err)
	}
	if req["method"] != "roots/list" {
		t.Fatalf("expected roots/list request, got %+v", req)
	}

	// Respond with valid r1.
	writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"id":      req["id"],
		"result": map[string]any{
			"roots": []map[string]any{{"uri": dirToFileURI(t, r1)}},
		},
	})

	deadline := time.Now().Add(2 * time.Second)
	for wsSet.Source() != fsguard.WorkspaceSourceMCPRoots {
		if time.Now().After(deadline) {
			t.Fatalf("raw JSON roots capability did not trigger sync; source=%q", wsSet.Source())
		}
		time.Sleep(15 * time.Millisecond)
	}
	if wsSet.Roots()[0] != wantR1.Root() {
		t.Fatalf("got root %v, want %q", wsSet.Roots(), wantR1.Root())
	}

	// Send roots/list_changed and INTENTIONALLY NEVER RESPOND to roots/list, then cancel ctx.
	// Shutdown must cancel runCtx promptly without waiting for rootsSyncTimeout (3s).
	writeMsg(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/roots/list_changed",
	})
	if err := dec.Decode(&req); err != nil {
		t.Fatalf("decode second roots/list request: %v", err)
	}

	shutdownStart := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(1500 * time.Millisecond):
		t.Fatalf("server shutdown hung waiting on unresponsive ListRoots (took >1.5s)")
	}
	if elapsed := time.Since(shutdownStart); elapsed > 1500*time.Millisecond {
		t.Fatalf("shutdown took %v, want <1.5s", elapsed)
	}
	if !shutdownCalled.Load() {
		t.Fatalf("OnShutdown was not called")
	}
	_ = c2sW.Close()
	_ = s2cR.Close()
}
