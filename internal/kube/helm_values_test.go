package kube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// values decodes a JSON object for a table case, so every case starts from fresh maps.
func values(t *testing.T, text string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("bad case JSON %s: %v", text, err)
	}
	return out
}

func sameJSON(t *testing.T, got any, want string) {
	t.Helper()
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var left, right any
	_ = json.Unmarshal(data, &left)
	if err := json.Unmarshal([]byte(want), &right); err != nil {
		t.Fatalf("bad want JSON: %v", err)
	}
	leftText, _ := json.Marshal(left)
	rightText, _ := json.Marshal(right)
	if string(leftText) != string(rightText) {
		t.Fatalf("got  %s\nwant %s", leftText, rightText)
	}
}

func TestCoalesceChartMatchesHelm(t *testing.T) {
	type chart struct {
		name   string
		values string
		deps   []chart
	}
	var build func(t *testing.T, c chart) valuesChart
	build = func(t *testing.T, c chart) valuesChart {
		out := valuesChart{name: c.name, values: values(t, c.values)}
		for _, dep := range c.deps {
			out.deps = append(out.deps, build(t, dep))
		}
		return out
	}
	cases := []struct {
		name   string
		chart  chart
		config string
		want   string
	}{
		{
			name:   "top level: maps merge, values replace, null deletes a default and stays without one",
			chart:  chart{name: "web", values: `{"replicas":1,"debug":true,"image":{"repository":"nginx","tag":"1.0"},"list":[1,2]}`},
			config: `{"replicas":3,"debug":null,"image":{"tag":"2.0"},"list":[3],"extra":null}`,
			want:   `{"replicas":3,"image":{"repository":"nginx","tag":"2.0"},"list":[3],"extra":null}`,
		},
		{
			name: "two subcharts, one under its alias, with globals and null deletion",
			chart: chart{
				name:   "shop",
				values: `{"replicas":1,"global":{"registry":"docker.io","image":{"pullPolicy":"IfNotPresent"}},"db":{"port":5432}}`,
				deps: []chart{
					{name: "cache", values: `{"size":1,"global":{"registry":"quay.io","image":{"tag":"latest"}}}`},
					// postgresql under its alias db: Helm stores the dependency renamed to the alias.
					{name: "db", values: `{"port":5433,"user":"app","global":{}}`},
				},
			},
			config: `{"replicas":3,"global":{"image":{"pullPolicy":"Always"}},"cache":{"size":2},"db":{"user":null}}`,
			want: `{
				"replicas":3,
				"global":{"registry":"docker.io","image":{"pullPolicy":"Always"}},
				"cache":{"size":2,"global":{"registry":"docker.io","image":{"pullPolicy":"Always","tag":"latest"}}},
				"db":{"port":5432,"global":{"registry":"docker.io","image":{"pullPolicy":"Always"}}}
			}`,
		},
		{
			name: "globals reach a subchart of a subchart, and a subchart without values gets a section",
			chart: chart{
				name: "top", values: `{"global":{"env":"prod"}}`,
				deps: []chart{{name: "a", values: `{"own":1}`, deps: []chart{{name: "b", values: `{}`}}}},
			},
			config: `{}`,
			want:   `{"global":{"env":"prod"},"a":{"own":1,"global":{"env":"prod"},"b":{"global":{"env":"prod"}}}}`,
		},
		{
			name: "a parent global wins over the subchart's own, a table global is not replaced by a scalar",
			chart: chart{
				name: "top", values: `{"global":{"tier":"gold","labels":{"team":"a"}}}`,
				deps: []chart{{name: "sub", values: `{"global":{"tier":"silver","labels":{"owner":"b"}}}`}},
			},
			config: `{"global":{"storage":"fast"},"sub":{"global":{"storage":{"class":"ssd"}}}}`,
			want: `{"global":{"tier":"gold","labels":{"team":"a"},"storage":"fast"},
				"sub":{"global":{"tier":"gold","labels":{"team":"a","owner":"b"},"storage":{"class":"ssd"}}}}`,
		},
		{
			name:   "a subchart section that is not a map is left as given",
			chart:  chart{name: "top", values: `{"global":{"env":"prod"}}`, deps: []chart{{name: "cache", values: `{"size":1}`}}},
			config: `{"cache":"off"}`,
			want:   `{"global":{"env":"prod"},"cache":"off"}`,
		},
		{
			name:   "a null subchart value deletes the subchart's default",
			chart:  chart{name: "top", values: `{}`, deps: []chart{{name: "cache", values: `{"size":1,"auth":{"enabled":true,"user":"x"}}`}}},
			config: `{"cache":{"auth":{"user":null}}}`,
			want:   `{"cache":{"auth":{"enabled":true},"size":1,"global":{}}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent := build(t, tc.chart)
			got, err := coalesceChart(parent, values(t, tc.config), helmCopyBudget)
			if err != nil {
				t.Fatal(err)
			}
			sameJSON(t, got, tc.want)
		})
	}
}

// A subchart's globals must not leak into its parent's when they are merged.
func TestCoalesceChartKeepsParentGlobals(t *testing.T) {
	parent := valuesChart{name: "top", values: values(t, `{"global":{"image":{"pullPolicy":"Always"}}}`), deps: []valuesChart{
		{name: "one", values: values(t, `{"global":{"image":{"tag":"one"}}}`)},
		{name: "two", values: values(t, `{}`)},
	}}
	got, err := coalesceChart(parent, map[string]any{}, helmCopyBudget)
	if err != nil {
		t.Fatal(err)
	}
	sameJSON(t, got["global"], `{"image":{"pullPolicy":"Always"}}`)
	sameJSON(t, got["two"], `{"global":{"image":{"pullPolicy":"Always"}}}`)
}

func TestCoalesceChartStopsAtTheCopyBudget(t *testing.T) {
	parent := valuesChart{name: "top", values: values(t, `{"global":{"big":{"a":1,"b":2,"c":3}}}`), deps: []valuesChart{{name: "x"}, {name: "y"}}}
	if _, err := coalesceChart(parent, map[string]any{}, 5); !errors.Is(err, errHelmValuesTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

func helmRecordWith(t *testing.T, chartValues, config string, dependencies ...[2]string) helmRecord {
	t.Helper()
	var record helmRecord
	record.Name, record.Namespace, record.Version = "shop", "apps", 1
	record.Chart.Metadata.Name = "shop"
	record.Chart.Values = values(t, chartValues)
	record.Config = values(t, config)
	for _, dependency := range dependencies {
		record.Chart.Metadata.Dependencies = append(record.Chart.Metadata.Dependencies, struct {
			Name  string `json:"name"`
			Alias string `json:"alias"`
		}{Name: dependency[0], Alias: dependency[1]})
	}
	return record
}

func TestHelmComputedValuesResolveSubchartsFromTheRelease(t *testing.T) {
	record := helmRecordWith(t,
		`{"global":{"storageClass":"fast"},"db":{"auth":{"password":"defaultpass123"}}}`,
		`{"redis":{"enabled":true},"global":{"imageRegistry":"mirror.local"}}`,
		[2]string{"postgresql", "db"}, [2]string{"redis", ""})
	got, note := record.computedValues(helmCopyBudget)
	if note != "" {
		t.Fatalf("note = %q", note)
	}
	sameJSON(t, got, `{
		"global":{"storageClass":"fast","imageRegistry":"mirror.local"},
		"db":{"auth":{"password":"defaultpass123"},"global":{"storageClass":"fast","imageRegistry":"mirror.local"}},
		"redis":{"enabled":true,"global":{"storageClass":"fast","imageRegistry":"mirror.local"}}
	}`)
	// The decoded release is not changed, so another view of it starts again from the stored values.
	sameJSON(t, record.Config, `{"redis":{"enabled":true},"global":{"imageRegistry":"mirror.local"}}`)

	detail := record.detail(helmRef{release: "shop", namespace: "apps", revision: 1})
	if strings.Contains(detail.ComputedValues, "defaultpass123") || !strings.Contains(detail.ComputedValues, redactedValue) {
		t.Fatalf("computed values not redacted:\n%s", detail.ComputedValues)
	}
	var computed map[string]any
	if err := yaml.Unmarshal([]byte(detail.ComputedValues), &computed); err != nil {
		t.Fatal(err)
	}
	if _, ok := computed["postgresql"]; ok {
		t.Fatalf("an aliased subchart was resolved under its chart name:\n%s", detail.ComputedValues)
	}
}

func TestHelmComputedValuesFallBackToTheTopLevelOverTheBudget(t *testing.T) {
	record := helmRecordWith(t, `{"global":{"big":{"a":1,"b":2}},"replicas":1}`, `{"replicas":2}`, [2]string{"one", ""}, [2]string{"two", ""})
	got, note := record.computedValues(3)
	if note == "" || !strings.HasPrefix(note, "# ") {
		t.Fatalf("note = %q", note)
	}
	sameJSON(t, got, `{"global":{"big":{"a":1,"b":2}},"replicas":2}`)
}

// The subcharts are read from the stored release's chart.metadata.dependencies.
func TestHelmReleaseComputesSubchartValuesFromStorage(t *testing.T) {
	fake, store := newHelmFixture(t)
	release := helmReleaseJSON("web", "apps", 11, "deployed", "", map[string]any{"global": map[string]any{"region": "eu"}})
	chart := release["chart"].(map[string]any)
	chart["metadata"].(map[string]any)["dependencies"] = []any{
		map[string]any{"name": "db", "alias": "db", "version": "1.0.0", "repository": "https://charts.example", "enabled": true},
		map[string]any{"name": "redis", "version": "2.0.0", "repository": "https://charts.example", "enabled": true},
	}
	store.addSecret("apps", "web", 11, "deployed", helmEncode(t, release))
	detail, err := NewService(newResolver(fake.asset())).HelmRelease(context.Background(), "cluster-1", "apps", "web", 11)
	if err != nil {
		t.Fatal(err)
	}
	var computed map[string]any
	if err := yaml.Unmarshal([]byte(detail.ComputedValues), &computed); err != nil {
		t.Fatal(err)
	}
	for _, subchart := range []string{"db", "redis"} {
		section, _ := computed[subchart].(map[string]any)
		sameJSON(t, section, `{"global":{"region":"eu"}}`)
	}
}

// A global list is copied into every subchart and charged to the budget: within it each subchart gets its own copy,
// beyond it the release falls back to the top-level merge.
func TestHelmGlobalListsCountAgainstTheCopyBudget(t *testing.T) {
	entries := make([]any, 1000)
	for index := range entries {
		entries[index] = map[string]any{"host": fmt.Sprintf("h-%d", index)}
	}
	build := func(subcharts int) helmRecord {
		var dependencies [][2]string
		for index := range subcharts {
			dependencies = append(dependencies, [2]string{fmt.Sprintf("sub-%d", index), ""})
		}
		record := helmRecordWith(t, `{}`, `{}`, dependencies...)
		record.Chart.Values = map[string]any{"global": map[string]any{"hosts": entries}}
		return record
	}

	within, note := build(20).computedValues(helmCopyBudget)
	if note != "" {
		t.Fatalf("20 subcharts with a 1000-entry global list went over the budget: %q", note)
	}
	first := within["sub-0"].(map[string]any)["global"].(map[string]any)["hosts"].([]any)
	second := within["sub-1"].(map[string]any)["global"].(map[string]any)["hosts"].([]any)
	if len(first) != 1000 || len(second) != 1000 {
		t.Fatalf("hosts = %d, %d", len(first), len(second))
	}
	first[0].(map[string]any)["host"] = "changed"
	if second[0].(map[string]any)["host"] != "h-0" {
		t.Fatal("subcharts share one copy of a global list")
	}

	over, note := build(40).computedValues(helmCopyBudget)
	if note == "" {
		t.Fatal("40 copies of a 1000-entry global list stayed within the budget")
	}
	if _, resolved := over["sub-0"]; resolved {
		t.Fatalf("a release over the budget still resolved its subcharts: %v", over["sub-0"])
	}
}

// Credentials passed down as globals or set under an aliased subchart are hidden in every copy.
func TestHelmComputedValuesRedactEverySubchartCopy(t *testing.T) {
	record := helmRecordWith(t,
		`{"global":{"auth":{"token":"globaltoken-12345"}}}`,
		`{"db":{"auth":{"password":"dbpassword-678"}}}`,
		[2]string{"postgresql", "db"}, [2]string{"redis", ""})
	detail := record.detail(helmRef{release: "shop", namespace: "apps", revision: 1})
	for _, secret := range []string{"globaltoken-12345", "dbpassword-678"} {
		if strings.Contains(detail.ComputedValues, secret) || strings.Contains(detail.Values, secret) {
			t.Fatalf("%s leaked:\n%s", secret, detail.ComputedValues)
		}
	}
	var computed map[string]any
	if err := yaml.Unmarshal([]byte(detail.ComputedValues), &computed); err != nil {
		t.Fatal(err)
	}
	token := func(section map[string]any) any {
		return section["global"].(map[string]any)["auth"].(map[string]any)["token"]
	}
	for _, section := range []map[string]any{computed, computed["db"].(map[string]any), computed["redis"].(map[string]any)} {
		if token(section) != redactedValue {
			t.Fatalf("global token not redacted in %v", section)
		}
	}
	if computed["db"].(map[string]any)["auth"].(map[string]any)["password"] != redactedValue {
		t.Fatalf("db password not redacted: %v", computed["db"])
	}
}
