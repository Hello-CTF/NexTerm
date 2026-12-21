package kube

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// pathEnvName is the environment variable a command is looked up in. Windows matches it case-insensitively.
const pathEnvName = "PATH"

// resolveExecProvider prepares an approved exec plugin to run with the user's login-shell PATH. The desktop app
// started from Finder, the Dock or a desktop launcher only has a minimal PATH, so a bare command such as aws or
// gke-gcloud-auth-plugin would not be found, and the programs the plugin starts would miss it too. A PATH set in
// the kubeconfig is kept for the plugin's own children, but the command is always looked up in the user's PATH:
// the approval covers the command name, so the kubeconfig must not be able to point it at another program. When
// the lookup fails the command stays as written so client-go reports the missing program itself.
func resolveExecProvider(exec *clientcmdapi.ExecConfig, searchPath string) {
	if exec == nil {
		return
	}
	if _, ok := execEnvValue(exec.Env, pathEnvName); !ok && searchPath != "" {
		exec.Env = append(slices.Clone(exec.Env), clientcmdapi.ExecEnvVar{Name: pathEnvName, Value: searchPath})
	}
	if searchPath == "" || hasPathSeparator(exec.Command) {
		return
	}
	if resolved, ok := lookPathIn(exec.Command, searchPath); ok {
		exec.Command = resolved
	}
}

// execPath is the PATH an exec plugin runs with: the policy's login-shell PATH, else the process PATH.
func (p Policy) execPath() string {
	if path := p.ExecPath(); path != "" {
		return path
	}
	return os.Getenv(pathEnvName)
}

func execEnvValue(env []clientcmdapi.ExecEnvVar, name string) (string, bool) {
	value, found := "", false
	for _, item := range env {
		if envNameEqual(item.Name, name) {
			value, found = item.Value, true
		}
	}
	return value, found
}

func hasPathSeparator(command string) bool {
	return command == "" || strings.ContainsRune(command, '/') || strings.ContainsRune(command, filepath.Separator) ||
		filepath.VolumeName(command) != ""
}

// lookPathIn finds an executable in a PATH list like exec.LookPath does, but against the given list. Relative
// entries are skipped, as exec.LookPath refuses results from the current directory.
func lookPathIn(name, pathList string) (string, bool) {
	for _, dir := range filepath.SplitList(pathList) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		if found, ok := findExecutable(filepath.Join(dir, name)); ok {
			return found, true
		}
	}
	return "", false
}
