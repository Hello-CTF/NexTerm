package kube

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

func execKubeconfig(command, env string) string {
	exec := "{apiVersion: client.authentication.k8s.io/v1, command: " + command + ", args: [eks, get-token]" + env + "}"
	return strings.Replace(sampleKubeconfig, "{apiVersion: client.authentication.k8s.io/v1, command: aws, args: [eks, get-token]}", exec, 1)
}

// approvedPolicy approves the sample plugin with command and env and serves shellPath as the user's PATH.
func approvedPolicy(command string, shellPath string, env ...string) Policy {
	return Policy{
		LocalKubeconfig: true,
		Approvals:       &memoryApprovals{hashes: []string{NewExecPlugin(command, []string{"eks", "get-token"}, env).Hash}},
		ExecPath:        func() string { return shellPath },
	}
}

func approvalDetail(err error) (execPluginApprovalDetail, bool) {
	var ipcErr *ipc.Error
	if !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeNeedsConfirm {
		return execPluginApprovalDetail{}, false
	}
	detail, ok := ipcErr.Detail.(execPluginApprovalDetail)
	return detail, ok
}

func TestExecPluginHashWithoutEnvIsUnchanged(t *testing.T) {
	// Approvals stored before the environment was covered keep matching plugins that set none.
	for _, testCase := range []struct {
		command string
		args    []string
		want    string
	}{
		{"aws", []string{"eks", "get-token"}, "51864bde05280e841c65289d2b11288622d979e0f2dbc697b43085967468ba9d"},
		{"gke-gcloud-auth-plugin", nil, "66ebe937a881f821699c1e546382f94cd189894120375940fe3b6bfe5782b6bb"},
	} {
		if got := NewExecPlugin(testCase.command, testCase.args, nil).Hash; got != testCase.want {
			t.Fatalf("%s hash = %s, want %s", testCase.command, got, testCase.want)
		}
		if got := NewExecPlugin(testCase.command, testCase.args, []string{}).Hash; got != testCase.want {
			t.Fatalf("%s hash with empty env = %s", testCase.command, got)
		}
	}
}

func TestExecPluginApprovalCoversEnv(t *testing.T) {
	plain := NewExecPlugin("aws", []string{"eks"}, nil)
	withEnv := NewExecPlugin("aws", []string{"eks"}, []string{"PATH=/x", "AWS_PROFILE=prod"})
	if withEnv.Hash == plain.Hash || NewExecPlugin("aws", []string{"eks"}, []string{"AWS_PROFILE=dev", "PATH=/x"}).Hash == withEnv.Hash {
		t.Fatal("the environment does not change the approval")
	}
	if want := []string{"AWS_PROFILE=prod", "PATH=/x"}; !slices.Equal(withEnv.Env, want) {
		t.Fatalf("env = %q, want %q", withEnv.Env, want)
	}
	// The dialog sends the env back as shown, so the order the kubeconfig used does not matter.
	if NewExecPlugin("aws", []string{"eks"}, withEnv.Env).Hash != withEnv.Hash {
		t.Fatal("approving the listed env gives another hash")
	}
	// Repeated names keep their order, which decides the value the plugin sees.
	if NewExecPlugin("aws", nil, []string{"A=1", "A=2"}).Hash == NewExecPlugin("aws", nil, []string{"A=2", "A=1"}).Hash {
		t.Fatal("the order of repeated names is ignored")
	}

	asset := Asset{Kind: AssetKind, AuthKind: AuthKubeconfig, Secret: execKubeconfig("aws", ", env: [{name: PATH, value: /x}, {name: AWS_PROFILE, value: prod}]"), Options: Options{Context: "exec-ctx"}}
	approvals := &memoryApprovals{hashes: []string{NewExecPlugin("aws", []string{"eks", "get-token"}, nil).Hash}}
	policy := Policy{LocalKubeconfig: true, Approvals: approvals}
	_, _, err := restConfig(context.Background(), asset, policy, nil)
	detail, ok := approvalDetail(err)
	if !ok || !slices.Equal(detail.Plugin.Env, []string{"AWS_PROFILE=prod", "PATH=/x"}) {
		t.Fatalf("needs-confirm detail = %+v, %v", detail, err)
	}
	service := NewService(newResolver(asset), WithPolicy(policy))
	if _, err := service.ApproveExecPlugin(context.Background(), detail.Plugin.Command, detail.Plugin.Args, detail.Plugin.Env); err != nil {
		t.Fatal(err)
	}
	if _, _, err := restConfig(context.Background(), asset, policy, nil); err != nil {
		t.Fatalf("approved plugin with env refused: %v", err)
	}
}

func TestImportRefusesARelativeExecCommand(t *testing.T) {
	for command, wantError := range map[string]bool{"./bin/plugin": true, "bin/plugin": true, "kubelogin": false, filepath.Join(t.TempDir(), "kubelogin"): false} {
		text := execKubeconfig(command, "")
		items, err := ParseKubeconfig(context.Background(), text, Policy{LocalKubeconfig: true})
		if err != nil {
			t.Fatal(err)
		}
		item := contextsByName(items)["exec-ctx"]
		if wantError {
			if !strings.Contains(item.Error, "relative path") || item.Secret != "" || item.ExecPlugin != nil {
				t.Fatalf("%s: context = %+v", command, item)
			}
		} else if item.Error != "" || item.ExecPlugin == nil {
			t.Fatalf("%s: context = %+v", command, item)
		}
	}
}

func TestFindWithExtensionsFollowsLookPath(t *testing.T) {
	files := map[string]bool{`C:\bin\kubelogin.exe`: true, `C:\bin\kubelogin.cmd`: true, `C:\bin\tool.v2`: true, `C:\bin\aws.cmd`: true}
	isFile := func(path string) bool { return files[path] }
	extensions := pathExtensions(".COM;.EXE;;bat;.CMD")
	if want := []string{".com", ".exe", ".bat", ".cmd"}; !slices.Equal(extensions, want) {
		t.Fatalf("extensions = %q", extensions)
	}
	for name, want := range map[string]string{
		`C:\bin\kubelogin`:     `C:\bin\kubelogin.exe`, // PATHEXT order: .exe before .cmd
		`C:\bin\kubelogin.cmd`: `C:\bin\kubelogin.cmd`, // an extension is tried as written first
		`C:\bin\tool.v2`:       `C:\bin\tool.v2`,       // any extension, not only an executable one
		`C:\bin\aws`:           `C:\bin\aws.cmd`,
		`C:\bin\missing`:       "",
	} {
		if got, _ := findWithExtensions(name, extensions, isFile); got != want {
			t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}
	if !slices.Equal(pathExtensions(""), []string{".com", ".exe", ".bat", ".cmd"}) {
		t.Fatal("empty PATHEXT has no default")
	}
}
