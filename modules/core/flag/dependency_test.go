package flag_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/testutils/testconvert"
)

func strPtr(s string) *string { return &s }

func boolVariations() *map[string]*any {
	t, f := any(true), any(false)
	return &map[string]*any{"enabled": &t, "disabled": &f}
}

// boolFlag builds a flag always serving the given variation.
func boolFlag(variation string, deps ...flag.FlagDependency) *flag.InternalFlag {
	f := &flag.InternalFlag{
		Variations:  boolVariations(),
		DefaultRule: &flag.Rule{VariationResult: strPtr(variation)},
	}
	if len(deps) > 0 {
		f.DependsOn = &deps
	}
	return f
}

func resolverOf(flags map[string]flag.Flag) flag.Context {
	return flag.Context{
		DefaultSdkValue: false,
		GetFlag: func(name string) (flag.Flag, bool) {
			f, ok := flags[name]
			return f, ok
		},
	}
}

func dep(parent string, variation, notVariation *string) flag.FlagDependency {
	return flag.FlagDependency{Flag: parent, Variation: variation, NotVariation: notVariation}
}

func TestInternalFlag_Value_Dependencies(t *testing.T) {
	disabled := true
	past := time.Now().Add(-time.Hour)

	// scheduledDisabledParent returns a parent flag disabled by a due scheduled rollout step.
	scheduledDisabledParent := func() *flag.InternalFlag {
		return &flag.InternalFlag{
			Variations:  boolVariations(),
			DefaultRule: &flag.Rule{VariationResult: strPtr("enabled")},
			Scheduled: &[]flag.ScheduledStep{{
				InternalFlag: flag.InternalFlag{Disable: &disabled},
				Date:         &past,
			}},
		}
	}

	tests := []struct {
		name          string
		child         *flag.InternalFlag
		flags         map[string]flag.Flag
		noResolver    bool
		wantValue     any
		wantVariant   string
		wantErrorCode flag.ErrorCode
		wantDisabled  bool
		wantCacheable bool
	}{
		{
			name:  "no dependency",
			child: boolFlag("enabled"), flags: map[string]flag.Flag{},
			wantValue: true, wantVariant: "enabled", wantCacheable: true,
		},
		{
			name:      "variation met",
			child:     boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags:     map[string]flag.Flag{"parent": boolFlag("enabled")},
			wantValue: true, wantVariant: "enabled",
		},
		{
			name:      "variation not met",
			child:     boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags:     map[string]flag.Flag{"parent": boolFlag("disabled")},
			wantValue: false, wantVariant: flag.VariationSDKDefault, wantDisabled: true,
		},
		{
			name:      "notVariation met",
			child:     boolFlag("enabled", dep("parent", nil, strPtr("disabled"))),
			flags:     map[string]flag.Flag{"parent": boolFlag("enabled")},
			wantValue: true, wantVariant: "enabled",
		},
		{
			name:      "notVariation not met",
			child:     boolFlag("enabled", dep("parent", nil, strPtr("disabled"))),
			flags:     map[string]flag.Flag{"parent": boolFlag("disabled")},
			wantValue: false, wantVariant: flag.VariationSDKDefault, wantDisabled: true,
		},
		{
			name: "all dependencies must be met",
			child: boolFlag("enabled",
				dep("p1", strPtr("enabled"), nil), dep("p2", strPtr("enabled"), nil)),
			flags:     map[string]flag.Flag{"p1": boolFlag("enabled"), "p2": boolFlag("disabled")},
			wantValue: false, wantVariant: flag.VariationSDKDefault, wantDisabled: true,
		},
		{
			name:      "missing parent",
			child:     boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags:     map[string]flag.Flag{},
			wantValue: false, wantVariant: flag.VariationSDKDefault, wantDisabled: true,
		},
		{
			name:       "no resolver",
			child:      boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			noResolver: true,
			wantValue:  false, wantVariant: flag.VariationSDKDefault, wantDisabled: true,
		},
		{
			name:  "disabled parent is not met",
			child: boolFlag("enabled", dep("parent", nil, strPtr("disabled"))),
			flags: map[string]flag.Flag{"parent": &flag.InternalFlag{
				Variations: boolVariations(), Disable: &disabled,
				DefaultRule: &flag.Rule{VariationResult: strPtr("enabled")},
			}},
			wantValue: false, wantVariant: flag.VariationSDKDefault, wantDisabled: true,
		},
		{
			name:      "parent disabled by a scheduled rollout step is not met",
			child:     boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags:     map[string]flag.Flag{"parent": scheduledDisabledParent()},
			wantValue: false, wantVariant: flag.VariationSDKDefault, wantDisabled: true,
		},
		{
			name:  "chained dependencies met",
			child: boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags: map[string]flag.Flag{
				"parent":      boolFlag("enabled", dep("grandparent", strPtr("enabled"), nil)),
				"grandparent": boolFlag("enabled"),
			},
			wantValue: true, wantVariant: "enabled",
		},
		{
			name:  "chained dependencies broken at the top",
			child: boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags: map[string]flag.Flag{
				"parent":      boolFlag("enabled", dep("grandparent", strPtr("enabled"), nil)),
				"grandparent": boolFlag("disabled"),
			},
			wantValue: false, wantVariant: flag.VariationSDKDefault, wantDisabled: true,
		},
		{
			name:  "circular dependency",
			child: boolFlag("enabled", dep("other", strPtr("enabled"), nil)),
			flags: map[string]flag.Flag{
				"other": boolFlag("enabled", dep("child", strPtr("enabled"), nil)),
			},
			wantValue: false, wantVariant: flag.VariationSDKDefault, wantErrorCode: flag.ErrorFlagConfiguration,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flagCtx := resolverOf(tt.flags)
			if tt.flags != nil {
				tt.flags["child"] = tt.child
			}
			if tt.noResolver {
				flagCtx.GetFlag = nil
			}
			got, details := tt.child.Value("child", ffcontext.NewEvaluationContext("user"), flagCtx)
			assert.Equal(t, tt.wantValue, got)
			assert.Equal(t, tt.wantVariant, details.Variant)
			assert.Equal(t, tt.wantErrorCode, details.ErrorCode)
			assert.Equal(t, tt.wantCacheable, details.Cacheable)
			if tt.wantErrorCode != "" {
				assert.Equal(t, flag.ReasonError, details.Reason)
				assert.NotEmpty(t, details.ErrorMessage)
			}
		})
	}
}

// evaluationCtxAt returns an evaluation context evaluated at the given date.
func evaluationCtxAt(date time.Time) ffcontext.Context {
	ctx := ffcontext.NewEvaluationContext("user")
	ctx.AddCustomAttribute("gofeatureflag", map[string]any{"currentDateTime": date})
	return ctx
}

func TestInternalFlag_IsValid_Dependencies(t *testing.T) {
	tests := []struct {
		name    string
		dep     flag.FlagDependency
		wantErr bool
	}{
		{name: "variation", dep: flag.FlagDependency{Flag: "p", Variation: strPtr("enabled")}},
		{name: "notVariation", dep: flag.FlagDependency{Flag: "p", NotVariation: strPtr("enabled")}},
		{name: "missing flag name", dep: flag.FlagDependency{Variation: strPtr("enabled")}, wantErr: true},
		{name: "no condition", dep: flag.FlagDependency{Flag: "p"}, wantErr: true},
		{name: "both conditions", dep: flag.FlagDependency{Flag: "p", Variation: strPtr("a"), NotVariation: strPtr("b")}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := boolFlag("enabled", tt.dep)
			if tt.wantErr {
				assert.Error(t, f.IsValid())
				return
			}
			assert.NoError(t, f.IsValid())
		})
	}
}

func TestInternalFlag_Value_CircularDependencies(t *testing.T) {
	tests := []struct {
		name  string
		flags map[string]flag.Flag
	}{
		{
			name: "self dependency",
			flags: map[string]flag.Flag{
				"a": boolFlag("enabled", dep("a", strPtr("enabled"), nil)),
			},
		},
		{
			name: "cycle error is kept through the chain",
			flags: map[string]flag.Flag{
				"a": boolFlag("enabled", dep("b", strPtr("enabled"), nil)),
				"b": boolFlag("enabled", dep("c", strPtr("enabled"), nil)),
				"c": boolFlag("enabled", dep("a", strPtr("enabled"), nil)),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, details := tt.flags["a"].Value("a", ffcontext.NewEvaluationContext("user"), resolverOf(tt.flags))
			assert.Equal(t, false, got)
			assert.Equal(t, flag.ErrorFlagConfiguration, details.ErrorCode)
			assert.Contains(t, details.ErrorMessage, "circular dependency")
		})
	}
}

func TestInternalFlag_Value_SharedParentsAreResolvedOnce(t *testing.T) {
	const layers = flag.MaxDependencyDepth + 1 // the deepest chain the cap allows
	flags := map[string]flag.Flag{}
	name := func(layer, i int) string { return fmt.Sprintf("flag-%d-%d", layer, i) }
	for layer := 0; layer < layers; layer++ {
		for i := 0; i < 2; i++ {
			if layer == layers-1 {
				flags[name(layer, i)] = boolFlag("enabled")
				continue
			}
			flags[name(layer, i)] = boolFlag("enabled",
				dep(name(layer+1, 0), strPtr("enabled"), nil),
				dep(name(layer+1, 1), strPtr("enabled"), nil))
		}
	}
	lookups := 0
	flagCtx := flag.Context{
		DefaultSdkValue: false,
		GetFlag: func(n string) (flag.Flag, bool) {
			lookups++
			f, ok := flags[n]
			return f, ok
		},
	}
	got, details := flags[name(0, 0)].Value(name(0, 0), ffcontext.NewEvaluationContext("user"), flagCtx)
	assert.Equal(t, true, got)
	assert.Empty(t, details.ErrorCode)
	assert.Less(t, lookups, 4*layers)
}

func TestInternalFlag_Value_ParentInErrorIsSurfaced(t *testing.T) {
	enabledRule := &flag.Rule{VariationResult: strPtr("enabled")}
	// notVariation would be satisfied by the SDK default variant of a failed parent: the error must not be hidden.
	parent := &flag.InternalFlag{
		Variations: boolVariations(), DefaultRule: enabledRule, BucketingKey: strPtr("teamId"),
	}
	flags := map[string]flag.Flag{
		"parent":     parent,
		"child":      boolFlag("enabled", dep("parent", nil, strPtr("disabled"))),
		"grandchild": boolFlag("enabled", dep("child", strPtr("enabled"), nil)),
	}
	for _, name := range []string{"child", "grandchild"} {
		t.Run(name, func(t *testing.T) {
			got, details := flags[name].Value(name, ffcontext.NewEvaluationContext("user"), resolverOf(flags))
			assert.Equal(t, false, got)
			assert.Equal(t, flag.ReasonError, details.Reason)
			assert.Equal(t, flag.ErrorCodeTargetingKeyMissing, details.ErrorCode)
			assert.Equal(t, flag.VariationSDKDefault, details.Variant)
			assert.Contains(t, details.ErrorMessage, `dependency "parent" cannot be evaluated`)
			assert.False(t, details.Cacheable)
		})
	}
}

func TestInternalFlag_Value_UnmetParents(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	disabled := true
	past := now.Add(-time.Hour)
	enabledRule := &flag.Rule{VariationResult: strPtr("enabled")}
	tests := []struct {
		name  string
		child *flag.InternalFlag
		flags map[string]flag.Flag
	}{
		{
			name:  "parent disabled by a due scheduled step",
			child: boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags: map[string]flag.Flag{"parent": &flag.InternalFlag{
				Variations: boolVariations(), DefaultRule: enabledRule,
				Scheduled: &[]flag.ScheduledStep{{InternalFlag: flag.InternalFlag{Disable: &disabled}, Date: &past}},
			}},
		},
		{
			name:  "parent disabled by its disable field",
			child: boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags: map[string]flag.Flag{"parent": &flag.InternalFlag{
				Variations: boolVariations(), DefaultRule: enabledRule, Disable: &disabled,
			}},
		},
		{
			name:  "parent in an expired experimentation window",
			child: boolFlag("enabled", dep("parent", nil, strPtr("disabled"))),
			flags: map[string]flag.Flag{"parent": &flag.InternalFlag{
				Variations: boolVariations(), DefaultRule: enabledRule,
				Experimentation: &flag.ExperimentationRollout{
					Start: testconvert.Time(now.Add(-2 * time.Hour)), End: testconvert.Time(past),
				},
			}},
		},
		{
			name:  "parent in an experimentation window not started",
			child: boolFlag("enabled", dep("parent", nil, strPtr("disabled"))),
			flags: map[string]flag.Flag{"parent": &flag.InternalFlag{
				Variations: boolVariations(), DefaultRule: enabledRule,
				Experimentation: &flag.ExperimentationRollout{
					Start: testconvert.Time(now.Add(time.Hour)), End: testconvert.Time(now.Add(2 * time.Hour)),
				},
			}},
		},
		{
			name:  "missing parent",
			child: boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags: map[string]flag.Flag{},
		},
		{
			name:  "dependency without variation condition is not satisfied",
			child: boolFlag("enabled", flag.FlagDependency{Flag: "parent"}),
			flags: map[string]flag.Flag{"parent": boolFlag("enabled")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.flags["child"] = tt.child
			got, details := tt.child.Value("child", evaluationCtxAt(now), resolverOf(tt.flags))
			assert.Equal(t, flag.ReasonDisabled, details.Reason)
			assert.Equal(t, flag.VariationSDKDefault, details.Variant)
			assert.Equal(t, false, got)
			assert.Empty(t, details.ErrorCode)
			assert.False(t, details.Cacheable)
		})
	}
}
