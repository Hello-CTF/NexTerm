package kube

import (
	"errors"
	"strings"
	"testing"

	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

func TestBatchFilesAreRecognized(t *testing.T) {
	for path, want := range map[string]bool{
		`C:\Azure\wbin\az.cmd`: true, `C:\x\GCLOUD.CMD`: true, `C:\x\a.bat`: true, `C:\x\a.bat. .`: true,
		`C:\x\aws.exe`: false, `C:\x.cmd\kubelogin.exe`: false, `/usr/bin/aws`: false,
	} {
		if isBatchFile(path) != want {
			t.Fatalf("isBatchFile(%q) = %t", path, !want)
		}
	}
}

func TestBatchFileNamedWithoutItsExtensionIsRecognized(t *testing.T) {
	files := map[string]bool{`C:\tools\az.cmd`: true, `C:\tools\aws.exe`: true, `C:\tools\aws.cmd`: true}
	find := func(path string) (string, bool) {
		return findWithExtensions(path, pathExtensions(""), func(name string) bool { return files[name] })
	}
	for command, want := range map[string]string{
		`C:\tools\az`: `C:\tools\az.cmd`, `C:\tools\aws`: `C:\tools\aws.exe`, `C:\tools\gone`: `C:\tools\gone`,
	} {
		if got := pluginFile(command, find); got != want {
			t.Fatalf("pluginFile(%q) = %q, want %q", command, got, want)
		}
	}
}

func TestBatchCommandLine(t *testing.T) {
	const az = `C:\Program Files (x86)\Azure & Co\az.cmd`
	const prefix = `cmd.exe /e:on /v:off /d /s /c ""` + az + `"`
	for name, testCase := range map[string]struct {
		args []string
		want string
	}{
		"az":       {[]string{"account", "get-access-token", "--resource", "6dae42f8-4368-4678-94ff-3960e28e3630"}, ` account get-access-token --resource 6dae42f8-4368-4678-94ff-3960e28e3630`},
		"gcloud":   {[]string{"config", "config-helper", "--format=json"}, ` config config-helper "--format=json"`},
		"none":     {nil, ``},
		"special":  {[]string{"a b", "", "(1)", "a,b;c", "é"}, ` "a b" "" "(1)" "a,b;c" "é"`},
		"trailing": {[]string{`C:\dir\`, `C:\my dir\\`}, ` C:\dir\ "C:\my dir\\\\"`},
	} {
		got, err := batchCommandLine(az, testCase.args)
		if want := prefix + testCase.want + `"`; err != nil || got != want {
			t.Fatalf("%s: line = %q, %v; want %q", name, got, err, want)
		}
	}
	for _, arg := range []string{`"&calc&"`, `%PATH%`, `%CMDCMDLINE:~-1%&calc`, "a\r\ncalc", "a\ncalc", "nul\x00", `!x!`, `a^b`, `x&calc`, `a|b`, `a>b`, `a<b`} {
		_, err := batchCommandLine(az, []string{"ok", arg})
		var unsafe *unsafeBatchError
		if !errors.As(err, &unsafe) || unsafe.argument != arg {
			t.Fatalf("%q: err = %v", arg, err)
		}
		if message := unsafe.ipcError(az).Message; !strings.Contains(message, "characters % ! ^ & | < >") {
			t.Fatalf("message = %q", message)
		}
	}
	if _, err := batchCommandLine(`C:\%TEMP%\az.cmd`, nil); err == nil {
		t.Fatal("a script path with a variable was accepted")
	}
}

func TestBatchEnvironment(t *testing.T) {
	safe := []clientcmdapi.ExecEnvVar{{Name: "PATH", Value: `C:\Program Files (x86)\x;C:\y`}, {Name: "HTTPS_PROXY", Value: "http://proxy:3128"}}
	if err := checkBatchEnv(safe); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"a&calc", `"`, "%X%", "a|b", "a>b", "a<b", "!x!", "^", "a\nb"} {
		var unsafe *unsafeBatchError
		if err := checkBatchEnv(append(safe, clientcmdapi.ExecEnvVar{Name: "X", Value: value})); !errors.As(err, &unsafe) || unsafe.variable != "X" {
			t.Fatalf("%q: err = %v", value, err)
		}
	}
}
