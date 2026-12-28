package sdk

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Metadata is the adapter's plugin.json file (adapters/<dir>/plugin.json).
//
// The same file serves two readers:
//   - scripts/build-index.py reads the index fields (id, name, description,
//     version, kind, license, permissions, tags, homepage, author);
//   - the adapter embeds it (//go:embed plugin.json) and returns Metadata.Info()
//     from plugin.register, so the registration and the published index never
//     drift apart.
//
// Extra fields (for example "schema") are preserved in Schema.
type Metadata struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Version     string          `json:"version"`
	Kind        string          `json:"kind"`
	License     string          `json:"license"`
	Permissions []string        `json:"permissions"`
	Tags        []string        `json:"tags"`
	Homepage    string          `json:"homepage"`
	Author      string          `json:"author"`
	Events      []string        `json:"events"`
	Schema      json.RawMessage `json:"schema"`
}

// ParseMetadata parses plugin.json and applies defaults: Name falls back to
// ID, Kind to "adapter". ID and Version are required.
func ParseMetadata(raw []byte) (Metadata, error) {
	var m Metadata
	if err := json.Unmarshal(raw, &m); err != nil {
		return Metadata{}, fmt.Errorf("parse plugin.json: %w", err)
	}
	m.ID = strings.TrimSpace(m.ID)
	m.Name = strings.TrimSpace(m.Name)
	m.Version = strings.TrimSpace(m.Version)
	m.Kind = strings.TrimSpace(m.Kind)
	if m.ID == "" {
		return Metadata{}, errors.New("plugin.json: id is required")
	}
	if m.Version == "" {
		return Metadata{}, errors.New("plugin.json: version is required")
	}
	if m.Name == "" {
		m.Name = m.ID
	}
	if m.Kind == "" {
		m.Kind = "adapter"
	}
	if m.Schema != nil && len(strings.TrimSpace(string(m.Schema))) == 0 {
		m.Schema = nil
	}
	return m, nil
}

// Info builds the plugin.register response from the metadata.
func (m Metadata) Info() Info {
	return Info{
		Name:        m.Name,
		Version:     m.Version,
		Description: m.Description,
		Kind:        m.Kind,
		Events:      m.Events,
		Permissions: m.Permissions,
		Schema:      m.Schema,
	}
}

// RegisterJSON returns the bare plugin.register response object (not wrapped
// in a result envelope, matching the ABI examples).
func (m Metadata) RegisterJSON() string {
	return JSON(m.Info())
}
