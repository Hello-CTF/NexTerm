//go:build !windows

package shellenv

import "time"

// PATH returns the PATH programs are looked up in: the login shell's PATH merged with the process PATH. When
// nothing is cached it waits at most wait, like Env.
func (r *Resolver) PATH(wait time.Duration) string {
	return EnvValue(r.Env(wait), "PATH")
}
