package flag_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/testutils/testconvert"
)

// betaFlag serves "enabled" to the user "beta-user" and "disabled" to everybody else.
func betaFlag(deps ...flag.FlagDependency) *flag.InternalFlag {
	f := boolFlag("disabled", deps...)
	f.Rules = &[]flag.Rule{{
		Name:            testconvert.String("beta"),
		Query:           testconvert.String(`key eq "beta-user"`),
		VariationResult: strPtr("enabled"),
	}}
	return f
}

func appliesTo(parent, variation string, variations ...string) flag.FlagDependency {
	d := dep(parent, strPtr(variation), nil)
	d.AppliesTo = variations
	return d
}

func TestInternalFlag_Value_DependencyAppliesTo(t *testing.T) {
	tests := []struct {
		name    string
		parent  *flag.InternalFlag
		child   *flag.InternalFlag
		user    string
		want    bool
		reason  flag.ResolutionReason
		lookups int
	}{
		{
			name:   "unmet, the flag would serve a variation the dependency binds",
			parent: boolFlag("disabled"),
			child:  betaFlag(appliesTo("p", "enabled", "enabled")),
			user:   "beta-user", want: false, reason: flag.ReasonDisabled, lookups: 1,
		},
		{
			name:   "unmet, the flag would serve a variation the dependency does not bind",
			parent: boolFlag("disabled"),
			child:  betaFlag(appliesTo("p", "enabled", "enabled")),
			user:   "other-user", want: false, reason: flag.ReasonDefault, lookups: 0,
		},
		{
			name:   "met, the flag serves the bound variation",
			parent: boolFlag("enabled"),
			child:  betaFlag(appliesTo("p", "enabled", "enabled")),
			user:   "beta-user", want: true, reason: flag.ReasonTargetingMatch, lookups: 1,
		},
		{
			name:   "several variations are bound",
			parent: boolFlag("disabled"),
			child:  betaFlag(appliesTo("p", "enabled", "enabled", "disabled")),
			user:   "other-user", want: false, reason: flag.ReasonDisabled, lookups: 1,
		},
		{
			name:   "a dependency without appliesTo still gates every variation",
			parent: boolFlag("disabled"),
			child:  betaFlag(dep("p", strPtr("enabled"), nil)),
			user:   "other-user", want: false, reason: flag.ReasonDisabled, lookups: 1,
		},
		{
			name:   "an unmet dependency without appliesTo gates, whatever the other dependency says",
			parent: boolFlag("disabled"),
			child: betaFlag(
				dep("p", strPtr("enabled"), nil),
				appliesTo("p", "disabled", "enabled"),
			),
			user: "other-user", want: false, reason: flag.ReasonDisabled, lookups: 1,
		},
		{
			name:   "a parent used before and after the variation is selected is resolved once",
			parent: boolFlag("enabled"),
			child: betaFlag(
				dep("p", strPtr("enabled"), nil),
				appliesTo("p", "enabled", "enabled"),
			),
			user: "beta-user", want: true, reason: flag.ReasonTargetingMatch, lookups: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lookups := 0
			flags := map[string]flag.Flag{"p": tt.parent}
			flagCtx := flag.Context{
				DefaultSdkValue: false,
				GetFlag: func(name string) (flag.Flag, bool) {
					lookups++
					f, ok := flags[name]
					return f, ok
				},
			}
			got, details := tt.child.Value("child", ffcontext.NewEvaluationContext(tt.user), flagCtx)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.reason, details.Reason)
			assert.Empty(t, details.ErrorCode)
			assert.False(t, details.Cacheable)
			// the parent of a dependency that does not bind the served variation is not even resolved.
			assert.Equal(t, tt.lookups, lookups)
		})
	}
}

func TestInternalFlag_Value_DependencyAppliesToErrors(t *testing.T) {
	// the parent cannot be evaluated: it has no default rule.
	broken := &flag.InternalFlag{Variations: boolVariations()}
	flags := map[string]flag.Flag{"p": broken}
	child := betaFlag(appliesTo("p", "enabled", "enabled"))

	t.Run("a variation the dependency binds: the error of the parent is surfaced", func(t *testing.T) {
		_, details := child.Value("child", ffcontext.NewEvaluationContext("beta-user"), resolverOf(flags))
		assert.Equal(t, flag.ReasonError, details.Reason)
		assert.Contains(t, details.ErrorMessage, `dependency "p" cannot be evaluated`)
	})
	t.Run("a variation the dependency does not bind: the parent is not evaluated", func(t *testing.T) {
		got, details := child.Value("child", ffcontext.NewEvaluationContext("other-user"), resolverOf(flags))
		assert.Equal(t, false, got)
		assert.Equal(t, flag.ReasonDefault, details.Reason)
		assert.Empty(t, details.ErrorCode)
	})
}

func TestInternalFlag_Value_DependencyAppliesToCycle(t *testing.T) {
	flags := map[string]flag.Flag{
		"a": betaFlag(appliesTo("b", "enabled", "enabled")),
		"b": betaFlag(appliesTo("a", "enabled", "enabled")),
	}
	_, details := flags["a"].Value("a", ffcontext.NewEvaluationContext("beta-user"), resolverOf(flags))
	assert.Equal(t, flag.ErrorFlagConfiguration, details.ErrorCode)
	assert.Contains(t, details.ErrorMessage, "circular dependency")
}

func TestDependencyDiagnostics_AppliesTo(t *testing.T) {
	flags := map[string]flag.Flag{
		"p": boolFlag("enabled"),
		"known": boolFlag("enabled",
			appliesTo("p", "enabled", "enabled")),
		"typo": boolFlag("enabled",
			appliesTo("p", "enabled", "enable")),
	}
	assert.Equal(t,
		[]string{`flag "typo": dependency on flag "p" applies to variation "enable" which the flag does not define`},
		flag.DependencyDiagnostics(toInternal(flags)))
}
