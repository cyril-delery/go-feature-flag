package ffclient

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/retriever/fileretriever"
)

func TestGoFeatureFlag_FlagDependencies(t *testing.T) {
	flagFile := filepath.Join(t.TempDir(), "flags.yaml")
	content := `
parent:
  variations: {on: true, off: false}
  defaultRule: {variation: off}
met:
  variations: {on: true, off: false}
  defaultRule: {variation: on}
  dependsOn:
    - flag: parent
      notVariation: "on"
unmet:
  variations: {on: true, off: false}
  defaultRule: {variation: on}
  dependsOn:
    - flag: parent
      variation: "on"
orphan:
  variations: {on: true, off: false}
  defaultRule: {variation: on}
  dependsOn:
    - flag: unknown
      notVariation: "off"
two-levels:
  variations: {on: true, off: false}
  defaultRule: {variation: on}
  dependsOn:
    - flag: met
      variation: "on"
three-levels:
  variations: {on: true, off: false}
  defaultRule: {variation: on}
  dependsOn:
    - flag: two-levels
      variation: "on"
`
	require.NoError(t, os.WriteFile(flagFile, []byte(content), 0o600))
	g, err := New(Config{PollingInterval: time.Minute, Retriever: &fileretriever.Retriever{Path: flagFile}})
	require.NoError(t, err)
	defer g.Close()
	ctx := ffcontext.NewEvaluationContext("user")

	tests := []struct {
		flagName  string
		want      bool
		wantCode  flag.ErrorCode
		wantCache bool
	}{
		{flagName: "parent", want: false, wantCache: true},
		{flagName: "met", want: true},
		// an unmet dependency (or a missing parent) disables the flag: the SDK default is returned.
		{flagName: "unmet", want: false},
		{flagName: "orphan", want: false},
		{flagName: "two-levels", want: true},
		// the chain is one level over MaxDependencyDepth.
		{flagName: "three-levels", want: false, wantCode: flag.ErrorFlagConfiguration},
	}
	states := g.AllFlagsState(ctx)
	for _, tt := range tests {
		t.Run(tt.flagName, func(t *testing.T) {
			res, _ := g.BoolVariationDetails(tt.flagName, ctx, false)
			assert.Equal(t, tt.want, res.Value)
			assert.Equal(t, tt.wantCode, res.ErrorCode)
			assert.Equal(t, tt.wantCache, res.Cacheable)
			// the bulk evaluation (shared memo) gives the same answer.
			assert.Equal(t, tt.wantCode, states.GetFlags()[tt.flagName].ErrorCode)
			assert.Equal(t, res.Reason, states.GetFlags()[tt.flagName].Reason)
		})
	}
}

func TestGoFeatureFlag_GetFlagStatesSelection(t *testing.T) {
	flagFile := filepath.Join(t.TempDir(), "flags.yaml")
	require.NoError(t, os.WriteFile(flagFile, []byte(`
parent:
  variations: {on: true, off: false}
  defaultRule: {variation: on}
`), 0o600))
	g, err := New(Config{
		PollingInterval: 0,
		Retriever:       &fileretriever.Retriever{Path: flagFile},
	})
	require.NoError(t, err)
	ctx := ffcontext.NewEvaluationContext("user")

	states := g.GetFlagStates(ctx, []string{"parent", "unknown"})
	assert.Contains(t, states.GetFlags(), "parent")
	assert.NotContains(t, states.GetFlags(), "unknown")

	g.Close()
	closed := g.GetFlagStates(ctx, []string{"parent"})
	assert.Empty(t, closed.GetFlags())
}

func TestGoFeatureFlag_GetFlagStatesSelectionExcludesParent(t *testing.T) {
	flagFile := filepath.Join(t.TempDir(), "flags.yaml")
	require.NoError(t, os.WriteFile(flagFile, []byte(`
parent-on:
  variations: {on: true, off: false}
  defaultRule: {variation: "on"}
parent-off:
  variations: {on: true, off: false}
  defaultRule: {variation: "off"}
child-of-on:
  variations: {on: true, off: false}
  defaultRule: {variation: "on"}
  dependsOn:
    - flag: parent-on
      variation: "on"
child-of-off:
  variations: {on: true, off: false}
  defaultRule: {variation: "on"}
  dependsOn:
    - flag: parent-off
      variation: "on"
`), 0o600))
	g, err := New(Config{PollingInterval: 0, Retriever: &fileretriever.Retriever{Path: flagFile}})
	require.NoError(t, err)
	defer g.Close()
	ctx := ffcontext.NewEvaluationContext("user")

	tests := []struct {
		name       string
		selected   []string
		wantReason map[string]flag.ResolutionReason
	}{
		{
			name:       "parent met and not selected",
			selected:   []string{"child-of-on"},
			wantReason: map[string]flag.ResolutionReason{"child-of-on": flag.ReasonStatic},
		},
		{
			name:       "parent not met and not selected",
			selected:   []string{"child-of-off"},
			wantReason: map[string]flag.ResolutionReason{"child-of-off": flag.ReasonDisabled},
		},
		{
			name:     "both children, no parent selected",
			selected: []string{"child-of-on", "child-of-off"},
			wantReason: map[string]flag.ResolutionReason{
				"child-of-on":  flag.ReasonStatic,
				"child-of-off": flag.ReasonDisabled,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			all := g.GetFlagStates(ctx, tt.selected)
			states := all.GetFlags()
			require.Len(t, states, len(tt.wantReason))
			for name, reason := range tt.wantReason {
				assert.Empty(t, states[name].ErrorCode, name)
				assert.Equal(t, reason, states[name].Reason, name)
			}
			assert.NotContains(t, states, "parent-on")
			assert.NotContains(t, states, "parent-off")
		})
	}
}
