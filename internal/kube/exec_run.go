package kube

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	// maxPluginOutput bounds the error output kept from a plugin: its end, where the reason of a failure is.
	maxPluginOutput = 4 << 10
	// maxPluginCredential bounds the ExecCredential a plugin prints.
	maxPluginCredential = 1 << 20
	// pluginOutputGrace is how long a plugin that exited may leave its output open. A browser it started for the
	// sign-in can hold it for as long as the browser runs.
	pluginOutputGrace = time.Second
)

var errPluginNotFound = errors.New("credential plugin not found")

// pluginExitError is the exit code of a plugin that failed.
type pluginExitError int

func (e pluginExitError) Error() string { return fmt.Sprintf("exit code %d", int(e)) }

// runPlugin runs a credential plugin without standard input and returns its standard output. When ctx ends, the
// plugin and every process it started are killed. Processes that outlive a plugin which exited on its own, such as
// the browser of a sign-in, are left alone and can keep writing.
func runPlugin(ctx context.Context, command string, args, env []string, stderr *capture) ([]byte, error) {
	if relativeCommandPath(command) {
		return nil, errPluginNotFound
	}
	path := command
	if !hasPathSeparator(command) {
		// Only a command the lookup in the user's PATH did not find is still a bare name.
		found, err := exec.LookPath(command)
		// A batch file is only run after the checks made when the client was built with its path.
		if err != nil || (runtime.GOOS == "windows" && isBatchFile(found)) {
			return nil, errPluginNotFound
		}
		path = found
	}
	cmd, err := pluginCmd(path, args)
	if err != nil {
		return nil, err
	}
	cmd.Env = env
	stdout := &capture{limit: maxPluginCredential}
	stdoutDone, err := captureOutput(&cmd.Stdout, stdout)
	if err != nil {
		return nil, err
	}
	stderrDone, err := captureOutput(&cmd.Stderr, stderr)
	if err != nil {
		_ = cmd.Stdout.(*os.File).Close()
		return nil, err
	}
	tree, err := startPluginTree(cmd)
	_ = cmd.Stdout.(*os.File).Close()
	_ = cmd.Stderr.(*os.File).Close()
	if err != nil {
		return nil, err
	}
	defer tree.close()

	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case err = <-exited:
	case <-ctx.Done():
		tree.kill()
		<-exited
		err = ctx.Err()
	}
	grace := time.NewTimer(pluginOutputGrace)
	defer grace.Stop()
	for _, done := range []<-chan struct{}{stdoutDone, stderrDone} {
		select {
		case <-done:
		case <-grace.C:
			grace.Reset(0)
		}
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil, pluginExitError(exit.ExitCode())
	}
	if err != nil {
		return nil, err
	}
	data, complete := stdout.bytes()
	if !complete {
		return nil, errors.New("the credential is too large")
	}
	return data, nil
}

// captureOutput connects a stream of a command that has not started to a capture. The caller closes the stream's
// file once the command started; done closes when no process holds the stream any more.
func captureOutput(stream *io.Writer, into *capture) (done <-chan struct{}, err error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	*stream = writer
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = io.Copy(into, reader)
		_ = reader.Close()
	}()
	return ended, nil
}

// capture keeps up to limit bytes of a stream, its end when tail is set, and discards the rest.
type capture struct {
	limit int
	tail  bool

	mu      sync.Mutex
	data    []byte
	dropped bool
}

func (c *capture) Write(data []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data = append(c.data, data...)
	if over := len(c.data) - c.limit; over > 0 {
		c.dropped = true
		if c.tail {
			c.data = append(c.data[:0], c.data[over:]...)
		} else {
			c.data = c.data[:c.limit]
		}
	}
	return len(data), nil
}

func (c *capture) bytes() (data []byte, complete bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.data...), !c.dropped
}

func (c *capture) text() string {
	data, complete := c.bytes()
	text := string(data)
	if !complete {
		// The first line kept may start in the middle.
		if _, rest, found := strings.Cut(text, "\n"); found {
			text = rest
		}
	}
	return plainOutput(text)
}

// plainOutput makes the untrusted output of a program safe to show as text: without terminal escape sequences,
// control characters and the invisible characters that reorder or hide text.
func plainOutput(text string) string {
	runes := []rune(strings.ToValidUTF8(text, "\uFFFD"))
	var out strings.Builder
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case r == '\x1b':
			i = skipEscape(runes, i)
		case r == '\n' || r == '\t':
			out.WriteRune(r)
		case r == '\r':
			// A progress line that rewrites itself becomes one line per state.
			if i+1 < len(runes) && runes[i+1] != '\n' {
				out.WriteRune('\n')
			}
		case !unicode.IsControl(r) && !unicode.Is(unicode.Cf, r):
			out.WriteRune(r)
		}
	}
	return strings.TrimSpace(out.String())
}

// skipEscape returns the index of the last rune of the escape sequence that starts at i.
func skipEscape(runes []rune, i int) int {
	if i+1 >= len(runes) {
		return i
	}
	switch runes[i+1] {
	case '[': // CSI: parameters up to a final byte
		for j := i + 2; j < len(runes); j++ {
			if runes[j] >= 0x40 && runes[j] <= 0x7e {
				return j
			}
			if runes[j] < 0x20 {
				return j - 1
			}
		}
		return len(runes) - 1
	case ']', 'P', '^', '_', 'X': // OSC and other strings: up to BEL or ST, but never past the line
		for j := i + 2; j < len(runes); j++ {
			switch {
			case runes[j] == '\a':
				return j
			case runes[j] == '\x1b' && j+1 < len(runes) && runes[j+1] == '\\':
				return j + 1
			case runes[j] == '\n':
				return j - 1
			}
		}
		return len(runes) - 1
	}
	return i + 1
}
