package mcpx

import (
	"context"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gosuda/flats/internal/core"
)

// The MCP server of a client token with the read scope (docs/spec/built-in-auth.md, rules 40 and 41): tools/list holds
// only the read tools, a call of another tool fails with the category forbidden, and the resources stay.

// readTools are the read tools of rule 41. A tool that is not listed is hidden from a read token, a new one too, until
// the spec and this list name it.
var readTools = []string{
	"check_client", "get_client_skill", "guide", "list_flats", "get_flat", "list_versions", "get_draft", "get_logs",
	"get_approval", "get_network", "list_env", "list_secrets", "get_document", "get_design", "get_board",
	"get_board_share", "get_notebook", "get_sheet", "list_revisions", "get_revision", "get_runtime_reference",
	"get_content_types",
}

// readOnly limits the methods of a read server to the read tools.
func readOnly(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		switch method {
		case "tools/call":
			if p, _ := req.GetParams().(*mcp.CallToolParamsRaw); p == nil || !slices.Contains(readTools, p.Name) {
				res := &mcp.CallToolResult{}
				res.SetError(toolErr(refuse(core.ErrForbidden, "This token has the read scope: it calls only the read tools that tools/list shows"), ""))
				return res, nil
			}
		case "tools/list":
			res, err := next(ctx, method, req)
			if list, ok := res.(*mcp.ListToolsResult); ok {
				list.Tools = slices.DeleteFunc(list.Tools, func(t *mcp.Tool) bool { return !slices.Contains(readTools, t.Name) })
			}
			return res, err
		}
		return next(ctx, method, req)
	}
}
