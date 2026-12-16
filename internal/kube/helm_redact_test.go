package kube

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestHelmDetailScrubsHiddenValuesEverywhere(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString([]byte("TOPSECRETB"))
	manifest := `---
# Source: c/templates/cm.yaml
apiVersion: v1
kind: ConfigMap
metadata: {name: cfg}
data:
  my.cnf: |
    [client]
    password=TOPSECRET1
  rendered: "cookie TOPSECRET8 and ` + encoded + `"
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, annotations: {note: "uses TOPSECRET5"}}
spec:
  template:
    spec:
      containers:
      - name: a
        args: ["--password=TOPSECRET2", "--db-pass", "TOPSECRET6"]
        env:
        - {name: DB_PASS, value: TOPSECRET3}
---
apiVersion: v1
kind: Secret
metadata: {name: s}
data:
  key: ` + encoded + `
stringData:
  x: |
    # Source: fake
    TOPSECRET4
`
	record := helmRecord{Name: "web", Namespace: "apps", Version: 1, Manifest: manifest}
	record.Config = map[string]any{
		"pass": "TOPSECRET5", "dbPass": "TOPSECRET6", "passphrase": "TOPSECRET7", "erlangCookie": "TOPSECRET8",
		"auth":  map[string]any{"rootPassword": "TOPSECRET9", "adminPassword": "TOPSECRETA", "apiKey": "TOPSECRETB"},
		"short": map[string]any{"token": "abc"}, "replicas": 3, "image": "nginx",
	}
	record.Info.Notes = "Log in with TOPSECRET9. Your password is TOPSECRETC"
	record.Info.Description = "Upgrade failed: TOPSECRETA rejected"
	detail := record.detail(helmRef{release: "web", namespace: "apps", revision: 1})
	all, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{"TOPSECRET1", "TOPSECRET2", "TOPSECRET3", "TOPSECRET4", "TOPSECRET5", "TOPSECRET6", "TOPSECRET7",
		"TOPSECRET8", "TOPSECRET9", "TOPSECRETA", "TOPSECRETB", "TOPSECRETC", encoded} {
		if strings.Contains(string(all), leaked) {
			t.Errorf("%s leaked:\n%s", leaked, all)
		}
	}
	text := detail.Values + detail.ComputedValues + detail.Manifest + detail.Notes + detail.Description
	for _, kept := range []string{"replicas: 3", "image: nginx", "--db-pass", "# Source: c/templates/cm.yaml", "Upgrade failed: <redacted> rejected", "Log in with <redacted>."} {
		if !strings.Contains(text, kept) {
			t.Errorf("%q missing:\n%s", kept, all)
		}
	}
}

func TestSecretWordsCoverPassPassphraseAndCookie(t *testing.T) {
	for _, name := range []string{"DB_PASS", "dbPass", "SSH_PASSPHRASE", "erlangCookie", "SESSION_COOKIE"} {
		if !secretEnvName(name) {
			t.Errorf("%s is not treated as a credential", name)
		}
	}
	cases := map[string]string{
		"--password=x1":           "--password=<redacted>",
		"token: abc":              "token: <redacted>",
		"the password is hunter2": "the password is <redacted>",
		"replicas=3":              "replicas=3",
		"postgres://u:pw@db/app":  "postgres://u:<redacted>@db/app",
	}
	for input, want := range cases {
		if got := scrubText(input); got != want {
			t.Errorf("scrubText(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestHelmRowsScrubTheirDescription(t *testing.T) {
	fake, store := newHelmFixture(t)
	release := helmReleaseJSON("leaky", "apps", 1, "failed", "", map[string]any{"db": map[string]any{"password": "TOPSECRETD"}})
	release["info"].(map[string]any)["description"] = "Upgrade failed: TOPSECRETD rejected, token=TOPSECRETE"
	store.addSecret("apps", "leaky", 1, "failed", helmEncode(t, release))
	huge := helmReleaseJSON("huge", "apps", 1, "failed", "", map[string]any{"blob": strings.Repeat("x", helmMaxField)})
	huge["info"].(map[string]any)["description"] = "failed: password=TOPSECRETF"
	store.addSecret("apps", "huge", 1, "failed", helmEncode(t, huge))
	service := NewService(newResolver(fake.asset()))
	list, err := service.HelmReleases(context.Background(), "cluster-1", "apps")
	if err != nil {
		t.Fatal(err)
	}
	history, err := service.HelmHistory(context.Background(), "cluster-1", "apps", "leaky")
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := json.Marshal(append(list.Releases, history...))
	for _, leaked := range []string{"TOPSECRETD", "TOPSECRETE", "TOPSECRETF"} {
		if strings.Contains(string(rows), leaked) {
			t.Errorf("%s leaked:\n%s", leaked, rows)
		}
	}
	for _, row := range list.Releases {
		if row.Name == "huge" && (row.Error != "" || row.Description != "failed: password=<redacted>") {
			t.Errorf("huge = %+v", row)
		}
	}
}

func TestManifestSourcesAreDocumentComments(t *testing.T) {
	manifest := "---\n# Source: c/templates/a.yaml\n# Source: c/templates/b.yaml\napiVersion: v1\nkind: Secret\nmetadata: {name: s}\nstringData:\n  x: |\n    # Source: fake\n    value\n" +
		"---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: c}\n# Source: trailing\n"
	objects, err := manifestObjects(manifest)
	if err != nil || len(objects) != 2 {
		t.Fatalf("objects = %+v, %v", objects, err)
	}
	if !slices.Equal(objects[0].sources, []string{"# Source: c/templates/a.yaml", "# Source: c/templates/b.yaml"}) || len(objects[1].sources) != 0 {
		t.Fatalf("sources = %q, %q", objects[0].sources, objects[1].sources)
	}
}
