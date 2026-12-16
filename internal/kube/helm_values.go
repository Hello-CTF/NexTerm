package kube

import (
	"errors"

	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// helmGlobalKey is the values key Helm passes down to every subchart.
const helmGlobalKey = "global"

// helmCopyBudget bounds the value nodes copied while globals are passed down, so a release with many subcharts and
// large globals cannot multiply its size in memory.
const helmCopyBudget = 1 << 16

var errHelmValuesTooLarge = errors.New("helm values too large to resolve")

// valuesChart is a chart as Helm's value coalescing sees it: its name, its default values and its enabled subcharts,
// each named by its alias or, without one, its name. Coalescing consumes the values it is given.
type valuesChart struct {
	name   string
	values map[string]any
	deps   []valuesChart
}

// valuesChart is the chart a release stores. Helm stores the subcharts only as the dependencies of Chart.yaml, left
// as it enabled them: the disabled ones removed and each enabled one renamed to its alias. Their own charts are not
// stored, so a subchart's defaults are unknown here and it gets what its parent passes it, globals included.
func (r helmRecord) valuesChart() valuesChart {
	chart := valuesChart{name: r.Chart.Metadata.Name, values: valuesMap(cloneValue(r.Chart.Values))}
	seen := map[string]bool{}
	for _, dependency := range r.Chart.Metadata.Dependencies {
		name := firstOf(dependency.Alias, dependency.Name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		chart.deps = append(chart.deps, valuesChart{name: name, values: map[string]any{}})
	}
	return chart
}

func valuesMap(value any) map[string]any {
	if values, ok := value.(map[string]any); ok && values != nil {
		return values
	}
	return map[string]any{}
}

// computedValues coalesces the release's values as Helm's chartutil.CoalesceValues does. A release whose globals are
// too large to copy into each subchart within budget has only its top level merged, and says so in a leading comment.
func (r helmRecord) computedValues(budget int) (map[string]any, string) {
	values, err := coalesceChart(r.valuesChart(), valuesMap(cloneValue(r.Config)), budget)
	if err == nil {
		return values, ""
	}
	top := r.valuesChart()
	top.deps = nil
	values, _ = coalesceChart(top, valuesMap(cloneValue(r.Config)), budget)
	return values, "# " + msg.T("Subchart values are not resolved: the release's global values are too large to pass down") + "\n"
}

// coalesceChart merges a chart's defaults under the given values, as Helm 3's chartutil.CoalesceValues does:
//   - a value given replaces the default, except that maps merge key by key;
//   - a null value removes the key when there is a default to remove;
//   - each subchart's values are the parent's under the subchart's name, with the parent's globals merged over the
//     subchart's own, recursively.
//
// Unlike Helm, a global map is copied into each subchart before it is merged, so a subchart's globals never leak into
// its parent's; budget bounds those copies. A subchart whose values are not a map is left as given, where Helm fails.
func coalesceChart(chart valuesChart, dest map[string]any, budget int) (map[string]any, error) {
	c := coalescer{budget: budget}
	return dest, c.coalesce(chart, dest)
}

type coalescer struct{ budget int }

func (c *coalescer) coalesce(chart valuesChart, dest map[string]any) error {
	coalesceDefaults(chart.values, dest)
	for _, dependency := range chart.deps {
		section, ok := dest[dependency.name]
		if !ok {
			section = map[string]any{}
			dest[dependency.name] = section
		}
		table, ok := section.(map[string]any)
		if !ok || table == nil {
			continue
		}
		if err := c.globals(table, dest); err != nil {
			return err
		}
		if err := c.coalesce(dependency, table); err != nil {
			return err
		}
	}
	return nil
}

// coalesceDefaults is Helm's coalesceValues: the defaults fill in what dest lacks.
func coalesceDefaults(defaults, dest map[string]any) {
	for key, value := range defaults {
		given, ok := dest[key]
		switch {
		case !ok:
			dest[key] = value
		case given == nil:
			delete(dest, key)
		default:
			givenTable, givenIsTable := given.(map[string]any)
			defaultTable, defaultIsTable := value.(map[string]any)
			if givenIsTable && defaultIsTable {
				coalesceTables(givenTable, defaultTable, false)
			}
		}
	}
}

// coalesceTables is Helm's coalesceTablesFullKey: dst wins, src fills in what it lacks and, unless merging, a null in
// dst removes the key src has.
func coalesceTables(dst, src map[string]any, merge bool) {
	for key, value := range src {
		given, ok := dst[key]
		switch {
		case ok && given == nil && !merge:
			delete(dst, key)
		case !ok:
			dst[key] = value
		default:
			givenTable, givenIsTable := given.(map[string]any)
			srcTable, srcIsTable := value.(map[string]any)
			if givenIsTable && srcIsTable {
				coalesceTables(givenTable, srcTable, merge)
			}
		}
	}
}

// globals is Helm's coalesceGlobals: the parent's globals go into the subchart's, winning over them, map keys merged.
func (c *coalescer) globals(dest, parent map[string]any) error {
	destGlobals := map[string]any{}
	if value, ok := dest[helmGlobalKey]; ok {
		if destGlobals, ok = value.(map[string]any); !ok || destGlobals == nil {
			return nil
		}
	}
	parentGlobals := map[string]any{}
	if value, ok := parent[helmGlobalKey]; ok {
		if parentGlobals, ok = value.(map[string]any); !ok || parentGlobals == nil {
			return nil
		}
	}
	for key, value := range parentGlobals {
		if table, ok := value.(map[string]any); ok {
			copied, err := c.copy(table)
			if err != nil {
				return err
			}
			own, exists := destGlobals[key]
			if !exists {
				destGlobals[key] = copied
				continue
			}
			if ownTable, ok := own.(map[string]any); ok {
				coalesceTables(copied.(map[string]any), ownTable, true)
				destGlobals[key] = copied
			}
			continue
		}
		if own, exists := destGlobals[key]; exists {
			if _, ok := own.(map[string]any); ok {
				continue
			}
		}
		// Lists are copied too: each subchart's output holds its own copy, which the budget must count.
		copied, err := c.copy(value)
		if err != nil {
			return err
		}
		destGlobals[key] = copied
	}
	dest[helmGlobalKey] = destGlobals
	return nil
}

func (c *coalescer) copy(value any) (any, error) {
	c.budget--
	if c.budget < 0 {
		return nil, errHelmValuesTooLarge
	}
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			copied, err := c.copy(item)
			if err != nil {
				return nil, err
			}
			out[key] = copied
		}
		return out, nil
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			copied, err := c.copy(item)
			if err != nil {
				return nil, err
			}
			out[index] = copied
		}
		return out, nil
	default:
		return value, nil
	}
}
