package main

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildSchemaDependsOn(t *testing.T) {
	raw, err := buildSchema()
	require.NoError(t, err)
	var schema map[string]any
	require.NoError(t, json.Unmarshal(raw, &schema))

	defs := schema["$defs"].(map[string]any)
	dep, ok := defs["FlagDependency"].(map[string]any)
	require.True(t, ok, "FlagDependency must be defined")

	tests := []struct {
		name string
		got  any
		want any
	}{
		{"flag is required", dep["required"], []any{"flag"}},
		{"no unknown field", dep["additionalProperties"], false},
		{
			name: "exactly one of variation and notVariation",
			got:  dep["oneOf"],
			want: []any{
				map[string]any{"required": []any{"variation"}},
				map[string]any{"required": []any{"notVariation"}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.got)
		})
	}

	props := dep["properties"].(map[string]any)
	for _, field := range []string{"flag", "variation", "notVariation"} {
		t.Run("property "+field, func(t *testing.T) {
			p, ok := props[field].(map[string]any)
			require.True(t, ok)
			assert.NotEmpty(t, p["description"])
		})
	}

	t.Run("dependsOn is exposed on a flag but not on a scheduled step", func(t *testing.T) {
		// the DTO of a flag is the additionalProperties of the root schema.
		flagRef := schema["additionalProperties"].(map[string]any)["$ref"].(string)
		assert.Contains(t, flagRef, "DTO")
		flagDef := defs["DTO"].(map[string]any)["properties"].(map[string]any)
		assert.Contains(t, flagDef, "dependsOn")
		stepDef := defs["ScheduledStep"].(map[string]any)["properties"].(map[string]any)
		assert.NotContains(t, stepDef, "dependsOn")
	})
}
