//go:build windows

package supervisor

// maintainEndpoint has nothing to do on Windows: a named pipe exists while
// the helper serves it and no cleaner removes it.
func (s *Server) maintainEndpoint() (bool, error) {
	return false, nil
}
