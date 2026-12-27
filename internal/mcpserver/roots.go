package mcpserver

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/leonardodslourenco/arduino-mcp/internal/fsguard"
)

const rootsSyncTimeout = 3 * time.Second

// RootsUpdater applies validated MCP client root directories to an unpinned workspace set.
type RootsUpdater interface {
	IsPinned() bool
	UpdateMCPRoots(paths []string) (applied int, skipped int)
}

type rootsSyncer struct {
	updater RootsUpdater
	logger  *slog.Logger

	mu         sync.Mutex
	runCtx     context.Context
	closed     bool
	inFlight   bool
	dirty      bool
	syncedOnce bool
	doneCh     chan struct{}

	wg sync.WaitGroup
}

func newRootsSyncer(updater RootsUpdater, logger *slog.Logger) *rootsSyncer {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &rootsSyncer{
		updater: updater,
		logger:  logger,
	}
}

func sessionSupportsRoots(session *mcp.ServerSession) bool {
	if session == nil {
		return false
	}
	params := session.InitializeParams()
	return params != nil && params.Capabilities != nil && params.Capabilities.RootsV2 != nil
}

func (r *rootsSyncer) setRunContext(ctx context.Context) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.runCtx = ctx
	r.closed = false
	r.mu.Unlock()
}

func (r *rootsSyncer) stop() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.wg.Wait()
}

func (r *rootsSyncer) trigger(session *mcp.ServerSession) {
	if r == nil || r.updater == nil || r.updater.IsPinned() || !sessionSupportsRoots(session) {
		return
	}

	r.mu.Lock()
	if r.closed || r.runCtx == nil || r.runCtx.Err() != nil {
		r.mu.Unlock()
		return
	}
	if r.inFlight {
		r.dirty = true
		r.mu.Unlock()
		return
	}
	r.inFlight = true
	r.dirty = false
	r.doneCh = make(chan struct{})
	runCtx := r.runCtx
	r.wg.Add(1)
	r.mu.Unlock()

	go r.runLoop(session, runCtx)
}

func (r *rootsSyncer) ensureSynced(ctx context.Context, session *mcp.ServerSession) {
	if r == nil || r.updater == nil || r.updater.IsPinned() {
		return
	}

	var startRunCtx context.Context
	var ch chan struct{}
	var waitRunCtx context.Context

	r.mu.Lock()
	if !r.syncedOnce && !r.inFlight && !r.closed && sessionSupportsRoots(session) && r.runCtx != nil && r.runCtx.Err() == nil {
		r.inFlight = true
		r.dirty = false
		r.doneCh = make(chan struct{})
		startRunCtx = r.runCtx
		r.wg.Add(1)
	}
	if r.inFlight {
		ch = r.doneCh
		waitRunCtx = r.runCtx
	}
	r.mu.Unlock()

	if startRunCtx != nil {
		go r.runLoop(session, startRunCtx)
	}
	if ch == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if waitRunCtx != nil {
		select {
		case <-ch:
		case <-ctx.Done():
		case <-waitRunCtx.Done():
		}
		return
	}
	select {
	case <-ch:
	case <-ctx.Done():
	}
}

func (r *rootsSyncer) runLoop(session *mcp.ServerSession, runCtx context.Context) {
	defer r.wg.Done()

	for {
		reqCtx, cancel := context.WithTimeout(runCtx, rootsSyncTimeout)
		res, err := session.ListRoots(reqCtx, nil)
		cancel()

		if err == nil && res != nil {
			paths := make([]string, 0, len(res.Roots))
			uriSkipped := 0
			for _, root := range res.Roots {
				if root == nil {
					uriSkipped++
					continue
				}
				parsed, parseErr := fsguard.ParseFileURI(root.URI)
				if parseErr != nil {
					uriSkipped++
					r.logger.Warn("skipping invalid MCP root URI", "uri", root.URI, "error", parseErr)
					continue
				}
				paths = append(paths, parsed)
			}
			applied, guardSkipped := r.updater.UpdateMCPRoots(paths)
			r.logger.Info("synchronized MCP workspace roots",
				"applied", applied,
				"skipped", uriSkipped+guardSkipped,
			)
		} else if err != nil && runCtx.Err() == nil {
			r.logger.Warn("failed to list MCP client roots; keeping existing roots", "error", err)
		}

		r.mu.Lock()
		r.syncedOnce = true
		if r.dirty && !r.closed && runCtx.Err() == nil {
			r.dirty = false
			r.mu.Unlock()
			continue
		}
		r.inFlight = false
		if r.doneCh != nil {
			close(r.doneCh)
			r.doneCh = nil
		}
		r.mu.Unlock()
		return
	}
}
