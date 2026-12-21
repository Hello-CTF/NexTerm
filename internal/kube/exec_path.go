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

// resolveExecProvider prepares an approved exec plugin to run with the user's PATH. The desktop app started from
// Finder, the Dock or a desktop launcher only has a minimal PATH, so a bare command such as aws or
// gke-gcloud-auth-plugin would not be found, and the programs the plugin starts would miss it too. A PATH set in
// the kubeconfig stays in the plugin's environment, where the approval covers it, and the plugin's own children
// use it; the top-level command is still looked up in the user's PATH, as kubectl started from the user's shell
// would. When the lookup fails the command stays as written so client-go reports the missing program itself, and
// unresolved reports that, so the caller can look again once the PATH may have changed.
func resolveExecProvider(exec *clientcmdapi.ExecConfig, searchPath string) (unresolved bool) {
	if exec == nil {
		return false
	}
	if _, ok := execEnvValue(exec.Env, pathEnvName); !ok && searchPath != "" {
		exec.Env = append(slices.Clone(exec.Env), clientcmdapi.ExecEnvVar{Name: pathEnvName, Value: searchPath})
	}
	if hasPathSeparator(exec.Command) {
		return false
	}
	if resolved, ok := lookPathIn(exec.Command, searchPath); ok {
		exec.Command = resolved
		return false
	}
	return true
}

// execPath is the PATH an exec plugin runs with: the policy's user PATH, else the process PATH.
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

// relativeCommandPath reports an exec command such as ./bin/plugin. kubectl resolves it against the kubeconfig
// file's directory, which an imported kubeconfig no longer has.
func relativeCommandPath(command string) bool {
	return command != "" && hasPathSeparator(command) && !filepath.IsAbs(command)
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

// pathExtensions parses a PATHEXT value into lower-case extensions with their dot; an empty value gives the
// Windows default, as exec.LookPath does.
func pathExtensions(value string) []string {
	if value == "" {
		return []string{".com", ".exe", ".bat", ".cmd"}
	}
	var extensions []string
	for _, ext := range strings.Split(strings.ToLower(value), ";") {
		if ext == "" {
			continue
		}
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		extensions = append(extensions, ext)
	}
	return extensions
}

// findWithExtensions is the Windows executable lookup of exec.LookPath: a name that already has an extension is
// tried as written first, then each extension is appended in order.
func findWithExtensions(path string, extensions []string, isFile func(string) bool) (string, bool) {
	if filepath.Ext(path) != "" && isFile(path) {
		return path, true
	}
	for _, ext := range extensions {
		if candidate := path + ext; isFile(candidate) {
			return candidate, true
		}
	}
	return "", false
}
