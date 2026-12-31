package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/securefs"
)

func editToolDefinition() Tool {
	return newTool("edit", "Replace one exact text occurrence in a workspace file.", map[string]ToolField{"path": {Type: "string", Required: true}, "old_text": {Type: "string", Required: true}, "new_text": {Type: "string", Required: true}})
}
func editTool(ctx context.Context, c ToolConfig, args map[string]any) (any, error) {
	_ = ctx
	path, err := stringArg(args, "path", true)
	if err != nil {
		return nil, err
	}
	oldText, err := stringArg(args, "old_text", true)
	if err != nil {
		return nil, err
	}
	newText, ok := args["new_text"].(string)
	if !ok {
		return nil, fmt.Errorf("new_text must be a string")
	}
	target, err := resolvePath(path, c.Workspace)
	if err != nil {
		return nil, err
	}
	data, err := securefs.ReadFile(target)
	if err != nil {
		return nil, err
	}
	content := string(data)
	first := strings.Index(content, oldText)
	if first < 0 {
		return nil, fmt.Errorf("old_text was not found in the file")
	}
	if strings.Index(content[first+len(oldText):], oldText) >= 0 {
		return nil, fmt.Errorf("old_text occurs more than once; use a more specific match")
	}
	updated := content[:first] + newText + content[first+len(oldText):]
	if err = securefs.WriteFileAtomic(target, []byte(updated)); err != nil {
		return nil, err
	}
	return map[string]any{"path": path, "replaced": true}, nil
}
