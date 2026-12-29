package mcpserver

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// WorkbenchResourceURI is the SEP-1865 resource URI for the embedded Arduino Workbench UI.
	WorkbenchResourceURI = "ui://arduino-mcp/workbench.html"
	// WorkbenchResourceName is the programmatic MCP resource name.
	WorkbenchResourceName = "arduino-workbench"
	// WorkbenchResourceTitle is the human-readable MCP resource title.
	WorkbenchResourceTitle = "Arduino Workbench"
	// WorkbenchResourceMIMEType is the SEP-1865 MIME type for MCP App HTML documents.
	WorkbenchResourceMIMEType = "text/html;profile=mcp-app"
)

func workbenchResourceMeta() mcp.Meta {
	return mcp.Meta{
		"ui": map[string]any{
			"prefersBorder": false,
			"csp": map[string]any{
				"connectDomains":  []string{},
				"resourceDomains": []string{},
				"frameDomains":    []string{},
				"baseUriDomains":  []string{},
			},
		},
	}
}

func workbenchInlineToolMeta() mcp.Meta {
	return mcp.Meta{
		"ui": map[string]any{
			"resourceUri": WorkbenchResourceURI,
		},
	}
}

func workbenchAppOnlyToolMeta() mcp.Meta {
	return mcp.Meta{
		"ui": map[string]any{
			"resourceUri": WorkbenchResourceURI,
			"visibility":  []string{"app"},
		},
	}
}

func openWorkbenchToolMeta() mcp.Meta {
	return mcp.Meta{
		"ui": map[string]any{
			"resourceUri": WorkbenchResourceURI,
		},
		"com.google.antigravity/ui": map[string]any{
			"entrypoints": []map[string]any{
				{
					"type":                 "aux_pane",
					"title":                "Arduino Workbench",
					"hideFloatingComposer": false,
				},
				{
					"type":  "global",
					"title": "Arduino Workbench",
				},
			},
		},
	}
}

func registerWorkbenchResource(s *Server) {
	res := &mcp.Resource{
		URI:         WorkbenchResourceURI,
		Name:        WorkbenchResourceName,
		Title:       WorkbenchResourceTitle,
		Description: "Interactive SEP-1865 Arduino Workbench UI for environment readiness, Flash/RAM build deltas, and ESP32/ESP8266 crash backtraces.",
		MIMEType:    WorkbenchResourceMIMEType,
		Meta:        workbenchResourceMeta(),
	}
	if size := s.uiProvider.Size(); size > 0 {
		res.Size = int64(size)
	}
	s.mcp.AddResource(res, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		var uri string
		if req != nil && req.Params != nil {
			uri = req.Params.URI
		}
		if uri != WorkbenchResourceURI {
			return nil, mcp.ResourceNotFoundError(uri)
		}
		html, err := s.uiProvider.ReadWorkbenchHTML(ctx)
		if err != nil {
			s.logger.Error("failed to read workbench HTML resource", "source", s.uiProvider.Source(), "error", err)
			return nil, fmt.Errorf("workbench UI resource unavailable")
		}
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{
					URI:      WorkbenchResourceURI,
					MIMEType: WorkbenchResourceMIMEType,
					Text:     html,
					Meta:     workbenchResourceMeta(),
				},
			},
		}, nil
	})
}
