package mcp

import "sort"

// ToolAnnotations carries MCP tool behaviour hints. Pointer fields let
// callers distinguish "unspecified" from an explicit false.
type ToolAnnotations struct {
	ReadOnlyHint    *bool `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool `json:"destructiveHint,omitempty"`
}

func boolPtr(v bool) *bool { return &v }

func semanticSearchTool() Tool {
	return semanticSearchToolNamed("canopy_semantic_search")
}

func semanticSearchToolNamed(name string) Tool {
	return Tool{
		Name:        name,
		Annotations: &ToolAnnotations{ReadOnlyHint: boolPtr(true), DestructiveHint: boolPtr(false)},
		Description: "Rank code symbols and chunks using local structural embeddings and optional BM25 identifier matching.",
		InputSchema: Schema{Required: []string{"query"}, Properties: map[string]Property{
			"query":             {Type: "string", Description: "Natural-language or code query"},
			"top":               {Type: "integer", Description: "Maximum number of hits (default 10)"},
			"lang":              {Type: "string", Description: "Filter by file language"},
			"file":              {Type: "string", Description: "Filter by workspace-relative file or directory"},
			"kind":              {Type: "string", Description: "Filter by symbol or chunk kind"},
			"fastscan":          {Type: "boolean", Description: "Use FastScan scores without Matryoshka refinement"},
			"hybrid":            {Type: "boolean", Description: "Combine semantic and BM25 ranks with an exact identifier boost", Default: true},
			"path":              {Type: "string", Description: "Source root override when building the index"},
			"cache":             {Type: "string", Description: "Structural cache to use when building the index"},
			"vector_index":      {Type: "string", Description: "Search a saved CTQV index"},
			"include_generated": {Type: "boolean", Description: "Include generated source when building the index"},
			"generator":         {Type: "string", Description: "Filter by source generator when building the index"},
		}}.ToMap(),
	}
}

// Schema builds a JSON Schema object for MCP tool inputs.
type Schema struct {
	Properties map[string]Property
	Required   []string
}

// Property describes a single schema property.
type Property struct {
	Type        string     `json:"type,omitempty"`
	Description string     `json:"description,omitempty"`
	Enum        []string   `json:"enum,omitempty"`
	Items       *Property  `json:"items,omitempty"`
	OneOf       []Property `json:"oneOf,omitempty"`
	Default     any        `json:"default,omitempty"`
}

// ToMap converts a Schema to the map[string]any format expected by Tool.InputSchema.
func (s Schema) ToMap() map[string]any {
	result := map[string]any{
		"type": "object",
	}

	if len(s.Properties) > 0 {
		props := make(map[string]any, len(s.Properties))
		for name, prop := range s.Properties {
			props[name] = propertyToMap(prop)
		}
		result["properties"] = props
	}

	if len(s.Required) > 0 {
		sorted := make([]string, len(s.Required))
		copy(sorted, s.Required)
		sort.Strings(sorted)
		result["required"] = sorted
	}

	return result
}

func propertyToMap(p Property) map[string]any {
	m := make(map[string]any)
	if p.Type != "" {
		m["type"] = p.Type
	}
	if p.Description != "" {
		m["description"] = p.Description
	}
	if p.Default != nil {
		m["default"] = p.Default
	}
	if len(p.Enum) > 0 {
		m["enum"] = p.Enum
	}
	if p.Items != nil {
		m["items"] = propertyToMap(*p.Items)
	}
	if len(p.OneOf) > 0 {
		oneOf := make([]any, len(p.OneOf))
		for i, o := range p.OneOf {
			oneOf[i] = propertyToMap(o)
		}
		m["oneOf"] = oneOf
	}
	return m
}
