package kube

import (
	"errors"
	goruntime "runtime"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// Windows runs .bat and .cmd files through cmd.exe, which reads the command line before the batch file and the
// program it starts read their arguments. A quote, a percent sign or a line break can end an argument there and
// start another command, and so can a command separator where a batch file uses a value without its quotes (%~1,
// %NAME%). Quoting for all of these readers at once is not possible, because a batch file can hand its arguments on
// through call or a second cmd.exe, so such characters are refused and everything else is quoted.
const unsafeBatchCharacters = "\"%!^&|<>"

// unsafeBatchError reports an argument or environment variable a batch file cannot be given safely.
type unsafeBatchError struct{ argument, variable string }

func (e *unsafeBatchError) Error() string {
	if e.variable != "" {
		return "unsafe batch file variable " + e.variable
	}
	return "unsafe batch file argument " + e.argument
}

func (e *unsafeBatchError) ipcError(command string) *ipc.Error {
	if e.variable != "" {
		return ipc.WrapError(ipc.CodeBadParam, msg.Sprintf("The Kubernetes credential plugin %s is a batch file, which cannot safely be given the value of the environment variable %s in the kubeconfig; remove quotes and the characters %% ! ^ & | < > from it, or use a plugin that is an .exe file", command, e.variable), e)
	}
	return ipc.WrapError(ipc.CodeBadParam, msg.Sprintf("The Kubernetes credential plugin %s is a batch file, which cannot safely be given the argument %s; remove quotes and the characters %% ! ^ & | < > from it, or use a plugin that is an .exe file", command, e.argument), e)
}

// isBatchFile reports whether Windows runs path through cmd.exe. Windows ignores dots and spaces at the end of a
// file name.
func isBatchFile(path string) bool {
	name := strings.ToLower(strings.TrimRight(path, ". "))
	return strings.HasSuffix(name, ".bat") || strings.HasSuffix(name, ".cmd")
}

func unsafeForBatch(text, refused string) bool {
	return strings.ContainsFunc(text, func(r rune) bool { return r < ' ' || r == 0x7f || strings.ContainsRune(refused, r) })
}

// checkBatchEnv refuses kubeconfig environment variables that could run commands when a batch file expands them.
func checkBatchEnv(env []clientcmdapi.ExecEnvVar) error {
	for _, item := range env {
		if unsafeForBatch(item.Name, unsafeBatchCharacters) || unsafeForBatch(item.Value, unsafeBatchCharacters) {
			return &unsafeBatchError{variable: item.Name}
		}
	}
	return nil
}

// batchCommandLine is the cmd.exe command line that runs a batch file with args: no AutoRun commands (/d), no delayed
// expansion (/v:off) and one outer pair of quotes that cmd.exe removes (/s).
func batchCommandLine(script string, args []string) (string, error) {
	if unsafeForBatch(script, "\"%") {
		return "", &unsafeBatchError{argument: script}
	}
	var line strings.Builder
	line.WriteString(`cmd.exe /e:on /v:off /d /s /c ""` + script + `"`)
	for _, arg := range args {
		if unsafeForBatch(arg, unsafeBatchCharacters) {
			return "", &unsafeBatchError{argument: arg}
		}
		line.WriteString(" " + quoteBatchArgument(arg))
	}
	line.WriteString(`"`)
	return line.String(), nil
}

func quoteBatchArgument(arg string) string {
	plain := arg != "" && !strings.ContainsFunc(arg, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune(`-_./:\@+`, r)
	})
	if plain {
		return arg
	}
	// The program reads a backslash before the closing quote as escaping it.
	trailing := len(arg) - len(strings.TrimRight(arg, `\`))
	return `"` + arg + strings.Repeat(`\`, trailing) + `"`
}

// checkBatchPlugin refuses a batch file plugin that cannot be started safely, before anything runs.
func checkBatchPlugin(command string, args []string, env []clientcmdapi.ExecEnvVar) error {
	if goruntime.GOOS != "windows" {
		return nil
	}
	if command = pluginFile(command, findExecutable); !isBatchFile(command) {
		return nil
	}
	_, err := batchCommandLine(command, args)
	if err == nil {
		err = checkBatchEnv(env)
	}
	var unsafe *unsafeBatchError
	if errors.As(err, &unsafe) {
		return unsafe.ipcError(command)
	}
	return err
}

// pluginFile is the file Windows runs for a command: a path without an extension, such as C:\tools\az, can name a
// batch file.
func pluginFile(command string, find func(string) (string, bool)) string {
	if found, ok := find(command); ok {
		return found
	}
	return command
}
