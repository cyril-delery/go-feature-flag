package flag

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
)

// FlagDependency binds a flag to the state of another flag (the parent).
type FlagDependency struct {
	// Flag is the name of the parent flag.
	Flag string `json:"flag" yaml:"flag" toml:"flag" jsonschema:"title=flag,description=Name of the parent flag."` // nolint: lll

	// Variation is the variation the parent flag must resolve to for the dependency to be satisfied.
	// Exactly one of Variation and NotVariation must be set.
	Variation *string `json:"variation,omitempty" yaml:"variation,omitempty" toml:"variation,omitempty" jsonschema:"title=variation,description=Variation the parent flag must resolve to. Exactly one of variation and notVariation is required."` // nolint: lll

	// NotVariation is a variation the parent flag must not resolve to for the dependency to be satisfied.
	NotVariation *string `json:"notVariation,omitempty" yaml:"notVariation,omitempty" toml:"notVariation,omitempty" jsonschema:"title=notVariation,description=Variation the parent flag must not resolve to. Exactly one of variation and notVariation is required."` // nolint: lll

	// AppliesTo is the list of variations of the flag that are bound by this dependency: the dependency only gates
	// the flag when it would serve one of them. When empty, the dependency applies to all the variations.
	AppliesTo []string `json:"appliesTo,omitempty" yaml:"appliesTo,omitempty" toml:"appliesTo,omitempty" jsonschema:"title=appliesTo,description=Variations bound by the dependency: it only gates the flag when it would serve one of them. Empty means all of them."` // nolint: lll
}

const (
	circularDependencyMessage = "circular dependency between flags"
	maxDepthMessage           = "dependency chain too deep"

	// MaxDependencyDepth is the maximum number of parent levels followed when resolving the dependencies
	// of a flag. Real flag hierarchies are shallow, so a small value is enough: it keeps the evaluation cheap,
	// protects it (and the 1 MB stack of the WASM module) against very long chains, and flags a runaway
	// chain as a mistake. A flag with a chain of MaxDependencyDepth parents is evaluated, one more is a
	// configuration error. This is the only place where the limit is defined.
	MaxDependencyDepth = 2
)

// dependencyMemo keeps the state shared by the evaluations of one flag, or of one pass over a fixed set of flags.
// It is not safe for concurrent use.
type dependencyMemo struct {
	// parents are the parents already resolved. Only results that do not depend on the chain they were
	// resolved from are stored.
	parents map[string]memoizedParent
	// chain is the set of flags being resolved (add on entry, remove on exit), used to stop on cycles.
	chain map[string]struct{}
	// deepest is the longest chain reached since it was last reset, used to apply the depth cap to a
	// memoized parent exactly as if it was resolved again.
	deepest int
}

type memoizedParent struct {
	details ResolutionDetails
	// reach is how many levels of chain the resolution of the parent added below the flag depending on it.
	reach int
}

// bindsVariation reports if the dependency gates the given variation of the flag.
func (d FlagDependency) bindsVariation(variation string) bool {
	return len(d.AppliesTo) == 0 || slices.Contains(d.AppliesTo, variation)
}

func (d FlagDependency) isSatisfiedBy(parentVariation string) bool {
	switch {
	case d.Variation != nil:
		return parentVariation == *d.Variation
	case d.NotVariation != nil:
		return parentVariation != *d.NotVariation
	}
	return false
}

func (d FlagDependency) validate() error {
	if d.Flag == "" {
		return fmt.Errorf("dependsOn: missing flag name")
	}
	if (d.Variation == nil) == (d.NotVariation == nil) {
		return fmt.Errorf("dependsOn %q: exactly one of variation and notVariation is required", d.Flag)
	}
	return nil
}

// isChainError reports if the error comes from the shape of the chain (cycle or depth) and not from the parent
// itself: such a result depends on where the parent is resolved from, it must not be memoized.
func isChainError(details ResolutionDetails) bool {
	return details.ErrorCode == ErrorFlagConfiguration &&
		(strings.HasPrefix(details.ErrorMessage, circularDependencyMessage) ||
			strings.HasPrefix(details.ErrorMessage, maxDepthMessage))
}

func depthMessage(flagName string) string {
	return fmt.Sprintf("%s: more than %d levels of dependencies from flag %q",
		maxDepthMessage, MaxDependencyDepth, flagName)
}

// resolveParent returns the resolution details of the parent of a dependency, resolved once per memo, or the
// error code and message when the chain is invalid (depth cap). A missing parent is reported as a disabled one.
func resolveParent(
	dep FlagDependency,
	flagName string,
	evaluationCtx ffcontext.Context,
	flagContext Context,
) (ResolutionDetails, ErrorCode, string) {
	memo := flagContext.memo
	depth := len(memo.chain)
	entry, resolved := memo.parents[dep.Flag]
	if resolved {
		// same cap as a fresh resolution, so the result does not depend on what was evaluated before.
		if depth+entry.reach > MaxDependencyDepth {
			return ResolutionDetails{}, ErrorFlagConfiguration, depthMessage(flagName)
		}
		memo.deepest = max(memo.deepest, depth+entry.reach)
		return entry.details, "", ""
	}

	var parent Flag
	found := false
	if flagContext.GetFlag != nil {
		parent, found = flagContext.GetFlag(dep.Flag)
	}
	if !found {
		// a missing parent is an unmet dependency, not an error.
		return ResolutionDetails{Reason: ReasonDisabled}, "", ""
	}
	// only a parent that exists extends the chain: a missing one must not change the result of other flags.
	memo.deepest = max(memo.deepest, depth)
	if depth > MaxDependencyDepth {
		return ResolutionDetails{}, ErrorFlagConfiguration, depthMessage(flagName)
	}
	outer := memo.deepest
	memo.deepest = 0
	_, entry.details = parent.Value(dep.Flag, evaluationCtx, flagContext)
	entry.reach = max(memo.deepest-depth, 0)
	memo.deepest = max(outer, memo.deepest)
	if !isChainError(entry.details) {
		if memo.parents == nil {
			memo.parents = map[string]memoizedParent{}
		}
		memo.parents[dep.Flag] = entry
	}
	return entry.details, "", ""
}

// unmetDependency checks the dependencies of the flag selected by gates, all of them must be met.
// It returns true when one is unmet (missing parent, parent disabled, variation condition not satisfied): the
// flag is then disabled. A parent that cannot be evaluated, a cycle or a chain too deep are errors, returned as
// a non-empty error code and message.
func (f *InternalFlag) unmetDependency(
	flagName string,
	evaluationCtx ffcontext.Context,
	flagContext Context,
	gates func(FlagDependency) bool,
) (bool, ErrorCode, string) {
	var deps []FlagDependency
	for _, dep := range f.GetDependsOn() {
		if gates(dep) {
			deps = append(deps, dep)
		}
	}
	if len(deps) == 0 {
		return false, "", ""
	}
	flagContext = flagContext.WithMemo()
	memo := flagContext.memo
	if memo.chain == nil {
		memo.chain = map[string]struct{}{}
	}
	memo.chain[flagName] = struct{}{}
	defer delete(memo.chain, flagName)

	for _, dep := range deps {
		if _, inChain := memo.chain[dep.Flag]; inChain {
			return false, ErrorFlagConfiguration,
				fmt.Sprintf("%s %q and %q", circularDependencyMessage, flagName, dep.Flag)
		}
		details, code, message := resolveParent(dep, flagName, evaluationCtx, flagContext)
		if code != "" {
			return false, code, message
		}
		if isChainError(details) {
			return false, details.ErrorCode, details.ErrorMessage
		}
		if details.Reason == ReasonError {
			// a parent that cannot be evaluated is not an unmet dependency: hiding its error behind a disabled
			// flag would make the misconfiguration invisible, so the error is surfaced on the child.
			return false, details.ErrorCode,
				fmt.Sprintf("dependency %q cannot be evaluated: %s", dep.Flag, details.ErrorMessage)
		}
		if details.Reason == ReasonDisabled || !dep.isSatisfiedBy(details.Variant) {
			return true, "", ""
		}
	}
	return false, "", ""
}

// gatedByDependencies checks the dependencies of the effective flag selected by gates. It returns the details to
// give back to the caller, and true, when the flag must not be served: an unmet dependency disables it, and a
// dependency that cannot be evaluated is an error.
func (f *InternalFlag) gatedByDependencies(
	effective *InternalFlag,
	flagName string,
	evaluationCtx ffcontext.Context,
	flagContext Context,
	gates func(FlagDependency) bool,
) (ResolutionDetails, bool) {
	unmet, errorCode, message := effective.unmetDependency(flagName, evaluationCtx, flagContext, gates)
	switch {
	case errorCode != "":
		return ResolutionDetails{
			Variant:      VariationSDKDefault,
			Reason:       ReasonError,
			ErrorCode:    errorCode,
			ErrorMessage: message,
			Metadata:     f.GetMetadata(),
		}, true
	case unmet:
		return ResolutionDetails{
			Variant:   VariationSDKDefault,
			Reason:    ReasonDisabled,
			Cacheable: f.isCacheable(),
			Metadata:  f.GetMetadata(),
		}, true
	}
	return ResolutionDetails{}, false
}

// dependencyDiagnostics reports the problems of one dependency of the flag name, own being the variations the flag
// defines.
func dependencyDiagnostics(
	name string,
	dep FlagDependency,
	own map[string]bool,
	flags map[string]InternalFlag,
) []string {
	var out []string
	for _, v := range dep.AppliesTo {
		if !own[v] {
			out = append(out, fmt.Sprintf(
				"flag %q: dependency on flag %q applies to variation %q which the flag does not define",
				name, dep.Flag, v))
		}
	}
	parent, ok := flags[dep.Flag]
	if !ok {
		return append(out, fmt.Sprintf("flag %q depends on flag %q which does not exist", name, dep.Flag))
	}
	known := knownVariations(&parent)
	for _, v := range []*string{dep.Variation, dep.NotVariation} {
		if v != nil && !known[*v] {
			out = append(out, fmt.Sprintf(
				"flag %q: dependency on flag %q uses variation %q which the parent does not define",
				name, dep.Flag, *v))
		}
	}
	return out
}

// DependencyDiagnostics inspects the dependencies of a set of flags and returns one message per problem that
// makes a dependency never (or wrongly) satisfied: unknown parent, variation or notVariation that the parent does
// not define (a typo in notVariation is always satisfied), circular dependency and chain deeper than
// MaxDependencyDepth. Messages are sorted, the flags are never rejected: a parent may legitimately be absent.
func DependencyDiagnostics(flags map[string]InternalFlag) []string {
	names := slices.Sorted(maps.Keys(flags))
	var out []string
	for _, name := range names {
		f := flags[name]
		own := knownVariations(&f)
		for _, dep := range f.GetDependsOn() {
			out = append(out, dependencyDiagnostics(name, dep, own, flags)...)
		}
	}

	// Cycles and depth are checked on all the declared dependencies.
	const (
		inProgress = 1
		done       = 2
	)
	state := map[string]int{}
	depth := map[string]int{}
	hasDependents := map[string]bool{}
	var stack []string
	var visit func(name string)
	visit = func(name string) {
		state[name] = inProgress
		stack = append(stack, name)
		f := flags[name]
		for _, dep := range f.GetDependsOn() {
			if _, ok := flags[dep.Flag]; !ok {
				continue
			}
			hasDependents[dep.Flag] = true
			switch state[dep.Flag] {
			case inProgress:
				start := slices.Index(stack, dep.Flag)
				cycle := append(slices.Clone(stack[start:]), dep.Flag)
				out = append(out, fmt.Sprintf("%s: %s", circularDependencyMessage, strings.Join(cycle, " -> ")))
			case 0:
				visit(dep.Flag)
				depth[name] = max(depth[name], depth[dep.Flag]+1)
			default:
				depth[name] = max(depth[name], depth[dep.Flag]+1)
			}
		}
		stack = stack[:len(stack)-1]
		state[name] = done
	}
	for _, name := range names {
		if state[name] == 0 {
			visit(name)
		}
	}
	for _, name := range names {
		if depth[name] > MaxDependencyDepth && !hasDependents[name] {
			out = append(out, fmt.Sprintf("flag %q: %s, %d levels of dependencies (maximum %d)",
				name, maxDepthMessage, depth[name], MaxDependencyDepth))
		}
	}
	return out
}

// knownVariations returns the variations of the flag, including the ones added by its scheduled steps.
func knownVariations(f *InternalFlag) map[string]bool {
	known := map[string]bool{}
	for name := range f.GetVariations() {
		known[name] = true
	}
	if f.Scheduled != nil {
		for _, step := range *f.Scheduled {
			for name := range step.GetVariations() {
				known[name] = true
			}
		}
	}
	return known
}
