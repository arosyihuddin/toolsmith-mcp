package mcp

type ToolField struct {
	Type           string   `json:"type"`
	Description    string   `json:"description,omitempty"`
	Required       bool     `json:"required,omitempty"`
	Nullable       bool     `json:"-"`
	Enum           []string `json:"enum,omitempty"`
	Minimum        *int     `json:"minimum,omitempty"`
	Maximum        *int     `json:"maximum,omitempty"`
	MinLength      *int     `json:"minLength,omitempty"`
	MaxLength      *int     `json:"maxLength,omitempty"`
	MinItems       *int     `json:"minItems,omitempty"`
	MaxItems       *int     `json:"maxItems,omitempty"`
	Pattern        string   `json:"pattern,omitempty"`
	Default        any      `json:"default,omitempty"`
	ItemsType      string   `json:"-"`
	ItemsEnum      []string `json:"-"`
	ItemsMinLength *int     `json:"-"`
	ItemsMaxLength *int     `json:"-"`
}

type Tool struct {
	Risk        string               `json:"-"`
	Name        string               `json:"name"`
	Description string               `json:"description"`
	InputSchema map[string]any       `json:"inputSchema"`
	Fields      map[string]ToolField `json:"-"`
}

func intPtr(v int) *int { return &v }

func fieldSchema(fields map[string]ToolField) map[string]any {
	properties := make(map[string]any, len(fields))
	required := make([]string, 0)
	for name, field := range fields {
		property := map[string]any{}
		if field.Type != "any" {
			property["type"] = field.Type
		}
		if field.Nullable {
			property["type"] = []string{field.Type, "null"}
		}
		if field.Description != "" {
			property["description"] = field.Description
		}
		if len(field.Enum) > 0 {
			property["enum"] = field.Enum
		}
		if field.Minimum != nil {
			property["minimum"] = *field.Minimum
		}
		if field.Maximum != nil {
			property["maximum"] = *field.Maximum
		}
		if field.MinLength != nil {
			property["minLength"] = *field.MinLength
		}
		if field.MaxLength != nil {
			property["maxLength"] = *field.MaxLength
		}
		if field.MinItems != nil {
			property["minItems"] = *field.MinItems
		}
		if field.MaxItems != nil {
			property["maxItems"] = *field.MaxItems
		}
		if field.Pattern != "" {
			property["pattern"] = field.Pattern
		}
		if field.Default != nil {
			property["default"] = field.Default
		}
		if field.ItemsType != "" {
			itemSchema := map[string]any{"type": field.ItemsType}
			if len(field.ItemsEnum) > 0 {
				itemSchema["enum"] = field.ItemsEnum
			}
			if field.ItemsMinLength != nil {
				itemSchema["minLength"] = *field.ItemsMinLength
			}
			if field.ItemsMaxLength != nil {
				itemSchema["maxLength"] = *field.ItemsMaxLength
			}
			property["items"] = itemSchema
		}
		if field.MaxItems != nil {
			property["maxItems"] = *field.MaxItems
		}
		properties[name] = property
		if field.Required {
			required = append(required, name)
		}
	}
	schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func newTool(name, description string, fields map[string]ToolField) Tool {
	return Tool{Name: name, Description: description, Fields: fields, InputSchema: fieldSchema(fields)}
}

func toolDefinitions() []Tool {
	return []Tool{
		newTool("read", "Read a UTF-8 text file by path. Supports start_line/end_line or a path suffix such as file.ts:10-20.", map[string]ToolField{
			"path":       {Type: "string", Required: true, Description: "Absolute path or path relative to the configured workspace."},
			"start_line": {Type: "integer", Minimum: intPtr(1)}, "end_line": {Type: "integer", Minimum: intPtr(1)},
		}),
		newTool("write", "Write UTF-8 text to a file by path. Creates parent directories.", map[string]ToolField{
			"path": {Type: "string", Required: true}, "content": {Type: "string", Required: true},
		}),
		newTool("bash", "Run a shell command in the configured workspace. Mutating execution is gated by the shared permission and approval control plane.", map[string]ToolField{
			"command": {Type: "string", Required: true}, "workdir": {Type: "string"},
			"timeout_ms": {Type: "integer", Minimum: intPtr(100), Maximum: intPtr(120000), Default: 30000},
		}),
		newTool("fs_find", "Search files and directories by regular-expression pattern. Does not follow symbolic links.", map[string]ToolField{
			"pattern": {Type: "string"}, "path": {Type: "string"},
			"type":        {Type: "string", Enum: []string{"file", "directory", "both"}, Default: "both"},
			"hidden":      {Type: "boolean", Default: false},
			"max_results": {Type: "integer", Minimum: intPtr(1), Maximum: intPtr(1000), Default: 100},
			"max_depth":   {Type: "integer", Minimum: intPtr(0)},
		}),
	}
}
