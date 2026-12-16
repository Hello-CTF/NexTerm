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

func TestHelmScrubKeepsOrdinaryValues(t *testing.T) {
	manifest := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  annotations: {nginx.ingress.kubernetes.io/ssl-redirect: "true"}
spec:
  template:
    spec:
      tolerations: [{key: dedicated, value: gpu}]
      containers:
      - name: app
        image: docker.io/bitnami/postgresql:16
        args: ["--user=admin", "--conn=xTOPSECRET01x", "TOPSECRET01"]
        env:
        - {name: POSTGRES_USER, value: admin}
        - {name: MODE, value: enabled}
        - {name: MODE_DEDICATED, value: dedicated-gpu}
        volumeMounts: [{name: data, mountPath: /bitnami/postgresql}]
`
	record := helmRecord{Manifest: manifest}
	record.Chart.Values = map[string]any{
		"auth":        map[string]any{"username": "admin", "enabled": "enabled", "rootPassword": "TOPSECRET01"},
		"tolerations": []any{map[string]any{"key": "dedicated", "value": "gpu"}},
		"key":         "dedicated", "passthrough": "true", "tokenPath": "data", "user": "postgresql",
	}
	detail := record.detail(helmRef{})
	for _, kept := range []string{`ssl-redirect: "true"`, "value: admin", "value: enabled", "name: data", "value: dedicated", "key: dedicated",
		"value: dedicated-gpu", "--user=admin", "--conn=xTOPSECRET01x", "image: docker.io/bitnami/postgresql:16"} {
		if !strings.Contains(detail.Manifest, kept) {
			t.Errorf("%q was scrubbed:\n%s", kept, detail.Manifest)
		}
	}
	if strings.Contains(strings.ReplaceAll(detail.Manifest, "xTOPSECRET01x", ""), "TOPSECRET01") {
		t.Errorf("a standalone hidden value stayed:\n%s", detail.Manifest)
	}
	for _, kept := range []string{"username: admin", "key: dedicated", "passthrough: \"true\"", "user: postgresql", "enabled: enabled"} {
		if !strings.Contains(detail.ComputedValues, kept) {
			t.Errorf("%q was redacted from the values:\n%s", kept, detail.ComputedValues)
		}
	}
	if strings.Contains(detail.ComputedValues, "TOPSECRET01") || !strings.Contains(detail.ComputedValues, "tokenPath: <redacted>") {
		t.Errorf("values:\n%s", detail.ComputedValues)
	}
}

func TestCredentialKeys(t *testing.T) {
	for key, want := range map[string]bool{
		"password": true, "rootPassword": true, "DB_PASS": true, "dbPass": true, "db-passwd": true, "existingSecret": true, "apiKey": true,
		"API_KEY": true, "accessKey": true, "secretKey": true, "privateKey": true, "authToken": true, "erlangCookie": true, "passphrase": true,
		"dsn": true, "connectionString": true, "tokens": true, "credentials": true, "SECRET_KEY": true,
		"key": false, "auth": false, "user": false, "username": false, "passthrough": false, "ssl-redirect": false, "POSTGRES_USER": false,
		"MODE": false, "keyName": false, "authEnabled": false, "bypass": false, "compass": false,
	} {
		if credentialKey(key) != want {
			t.Errorf("credentialKey(%q) = %v", key, !want)
		}
	}
}
