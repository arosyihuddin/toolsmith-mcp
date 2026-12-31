package mcp

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
)

type Handler func(context.Context, map[string]any) (any, error)

type Registry struct {
	mu       sync.RWMutex
	tools    map[string]Tool
	handlers map[string]Handler
	upstream *upstreamManager
}

func NewRegistry() *Registry {
	return &Registry{tools: make(map[string]Tool), handlers: make(map[string]Handler)}
}

func (r *Registry) Register(tool Tool, handler Handler) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if tool.Name == "" || handler == nil {
		return fmt.Errorf("tool name and handler are required")
	}
	if _, exists := r.handlers[tool.Name]; exists {
		return fmt.Errorf("tool already registered: %s", tool.Name)
	}
	r.tools[tool.Name], r.handlers[tool.Name] = tool, handler
	return nil
}

func (r *Registry) List() []Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Tool, 0, len(r.tools))
	for _, tool := range r.tools {
		out = append(out, tool)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (r *Registry) Validate(name string, args map[string]any) error {
	r.mu.RLock()
	tool, ok := r.tools[name]
	r.mu.RUnlock()
	if !ok {
		return fmt.Errorf("unknown tool: %s", name)
	}
	if args == nil {
		args = map[string]any{}
	}
	return validateToolArguments(tool, args)
}

func (r *Registry) Call(ctx context.Context, name string, args map[string]any) (any, error) {
	r.mu.RLock()
	handler, ok := r.handlers[name]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
	if args == nil {
		args = map[string]any{}
	}
	if err := r.Validate(name, args); err != nil {
		return nil, err
	}
	return handler(ctx, args)
}

func validateToolArguments(tool Tool, args map[string]any) error {
	for name, field := range tool.Fields {
		value, exists := args[name]
		if !exists {
			if field.Required {
				return fmt.Errorf("%s is required", name)
			}
			continue
		}
		valid := false
		if value == nil && field.Nullable {
			valid = true
		} else {
			switch field.Type {
			case "string":
				text, ok := value.(string)
				valid = ok
				if valid && field.MinLength != nil && len(text) < *field.MinLength {
					return fmt.Errorf("%s must contain at least %d characters", name, *field.MinLength)
				}
				if valid && field.MaxLength != nil && len(text) > *field.MaxLength {
					return fmt.Errorf("%s must contain at most %d characters", name, *field.MaxLength)
				}
				if valid && field.Pattern != "" {
					matched, err := regexp.MatchString(field.Pattern, text)
					if err != nil || !matched {
						return fmt.Errorf("%s has an invalid format", name)
					}
				}
			case "number":
				number, ok := value.(float64)
				valid = ok
				if valid && field.Minimum != nil && number < float64(*field.Minimum) {
					return fmt.Errorf("%s must be at least %d", name, *field.Minimum)
				}
				if valid && field.Maximum != nil && number > float64(*field.Maximum) {
					return fmt.Errorf("%s must be at most %d", name, *field.Maximum)
				}
			case "integer":
				number, ok := value.(float64)
				valid = ok && number == float64(int(number))
				if valid && field.Minimum != nil && number < float64(*field.Minimum) {
					return fmt.Errorf("%s must be at least %d", name, *field.Minimum)
				}
				if valid && field.Maximum != nil && number > float64(*field.Maximum) {
					return fmt.Errorf("%s must be at most %d", name, *field.Maximum)
				}
			case "boolean":
				_, valid = value.(bool)
			case "object":
				_, valid = value.(map[string]any)
			case "null":
				valid = value == nil
			case "any":
				valid = true
			case "array":
				var items []any
				if typed, ok := value.([]any); ok {
					items = typed
				} else if typed, ok := value.([]string); ok {
					for _, item := range typed {
						items = append(items, item)
					}
				} else {
					return fmt.Errorf("%s must be an array", name)
				}
				valid = true
				if field.MinItems != nil && len(items) < *field.MinItems {
					return fmt.Errorf("%s must contain at least %d items", name, *field.MinItems)
				}
				if field.MaxItems != nil && len(items) > *field.MaxItems {
					return fmt.Errorf("%s must contain at most %d items", name, *field.MaxItems)
				}
				if field.MinItems != nil && len(items) < *field.MinItems {
					return fmt.Errorf("%s must contain at least %d items", name, *field.MinItems)
				}
				for _, item := range items {
					if field.ItemsType == "string" {
						text, ok := item.(string)
						if !ok {
							return fmt.Errorf("%s items must be strings", name)
						}
						if field.ItemsMinLength != nil && len(text) < *field.ItemsMinLength {
							return fmt.Errorf("%s items must contain at least %d characters", name, *field.ItemsMinLength)
						}
						if field.ItemsMaxLength != nil && len(text) > *field.ItemsMaxLength {
							return fmt.Errorf("%s items must contain at most %d characters", name, *field.ItemsMaxLength)
						}
						if field.ItemsMinLength != nil && len(text) < *field.ItemsMinLength {
							return fmt.Errorf("%s items must contain at least %d characters", name, *field.ItemsMinLength)
						}
						if field.ItemsMaxLength != nil && len(text) > *field.ItemsMaxLength {
							return fmt.Errorf("%s items must contain at most %d characters", name, *field.ItemsMaxLength)
						}
						if len(field.ItemsEnum) > 0 {
							matched := false
							for _, choice := range field.ItemsEnum {
								if text == choice {
									matched = true
									break
								}
							}
							if !matched {
								return fmt.Errorf("%s contains unsupported item %q", name, text)
							}
						}
					}
				}
			default:
				return fmt.Errorf("unsupported schema type %q for %s", field.Type, name)
			}
		}
		if !valid {
			return fmt.Errorf("%s must be %s", name, field.Type)
		}
		if len(field.Enum) > 0 {
			text, ok := value.(string)
			matched := false
			if ok {
				for _, choice := range field.Enum {
					if text == choice {
						matched = true
						break
					}
				}
			}
			if !matched {
				return fmt.Errorf("%s must be one of: %v", name, field.Enum)
			}
		}
	}
	for name := range args {
		if _, ok := tool.Fields[name]; !ok {
			return fmt.Errorf("unexpected argument: %s", name)
		}
	}
	return nil
}

func (r *Registry) Risk(name string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if tool, ok := r.tools[name]; ok && tool.Risk != "" {
		return tool.Risk
	}
	return toolRisk(name)
}

func (r *Registry) Has(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.handlers[name]
	return ok
}
func (r *Registry) removeUpstreamNotIn(active map[string]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for name, tool := range r.tools {
		if tool.Risk != "" && strings.Contains(name, "__") {
			server := strings.SplitN(name, "__", 2)[0]
			if !active[server] {
				delete(r.tools, name)
				delete(r.handlers, name)
			}
		}
	}
}
func (r *Registry) RefreshUpstream(ctx context.Context) error {
	r.mu.RLock()
	manager := r.upstream
	r.mu.RUnlock()
	if manager == nil {
		return nil
	}
	return manager.register(ctx, r)
}

func (r *Registry) Upsert(tool Tool, handler Handler) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if tool.Name == "" || handler == nil {
		return fmt.Errorf("tool name and handler are required")
	}
	r.tools[tool.Name] = tool
	r.handlers[tool.Name] = handler
	return nil
}
func (r *Registry) removeUpstreamServerToolsExcept(server string, keep map[string]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	prefix := server + "__"
	for name, tool := range r.tools {
		if strings.HasPrefix(name, prefix) && tool.Risk != "" && !keep[strings.TrimPrefix(name, prefix)] {
			delete(r.tools, name)
			delete(r.handlers, name)
		}
	}
}
