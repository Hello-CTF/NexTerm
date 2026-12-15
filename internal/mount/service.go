package mount

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

type Service struct {
	goos        string
	multiUser   bool
	auditor     Auditor
	runner      commandRunner
	newID       func() string
	now         func() time.Time
	onError     func(error)
	sessionHost func(context.Context, string) (string, error)
	// mu guards owned, busy and seq; it is never held while a command runs.
	mu    sync.Mutex
	owned map[string]ownedMount
	// busy holds the mount keys whose create or remove is running; the channel
	// closes when it ends.
	busy map[string]chan struct{}
	// seq numbers owned entries, so a listing does not prune a mount that was
	// recorded after it read the system table.
	seq uint64
}

type ownedMount struct {
	entry  Entry
	hostID string
	seq    uint64
}

func NewService(config Config) *Service {
	if config.CommandTimeout <= 0 {
		config.CommandTimeout = 30 * time.Second
	}
	if config.NewID == nil {
		config.NewID = ids.New
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	return &Service{
		goos:        runtime.GOOS,
		multiUser:   config.MultiUser,
		auditor:     config.Auditor,
		runner:      execRunner{timeout: config.CommandTimeout},
		newID:       config.NewID,
		now:         config.Now,
		onError:     config.OnError,
		sessionHost: config.SessionHost,
		owned:       make(map[string]ownedMount),
		busy:        make(map[string]chan struct{}),
	}
}

// reserve waits until no create or remove of key runs and then claims it, so
// operations on one mount point stay ordered while others proceed.
func (s *Service) reserve(ctx context.Context, key string) error {
	for {
		s.mu.Lock()
		done, busy := s.busy[key]
		if !busy {
			s.busy[key] = make(chan struct{})
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return ipc.WrapError(ipc.CodeIO, msg.T("Canceled"), ctx.Err())
		}
	}
}

// releaseLocked ends the claim reserve took. The caller holds s.mu.
func (s *Service) releaseLocked(key string) {
	close(s.busy[key])
	delete(s.busy, key)
}

// recordLocked stores an owned mount. The caller holds s.mu.
func (s *Service) recordLocked(key string, owned ownedMount) {
	s.seq++
	owned.seq = s.seq
	s.owned[key] = owned
}

func (s *Service) Start(context.Context) error {
	return nil
}

func (s *Service) Shutdown(context.Context) error {
	return nil
}

// MultiUserUnavailableReason explains why accounts-based servers do not mount disks: sshfs would run on
// the server with the service process's SSH configuration, keys and agent.
var MultiUserUnavailableReason = msg.T("The multi-user server does not support mounts: it would run sshfs on the server with the service process's SSH config and credentials")

// CapabilityFor adds the per-request owner check to Capability: a request that carries an account owner is
// never allowed to mount, even when the service was not flagged multi-user at assembly time.
func (s *Service) CapabilityFor(ctx context.Context) *string {
	if s.multiUser || ipc.OwnerID(ctx) != "" {
		reason := MultiUserUnavailableReason
		return &reason
	}
	return s.Capability()
}

func (s *Service) Capability() *string {
	if s.multiUser {
		reason := MultiUserUnavailableReason
		return &reason
	}
	if s.goos == "darwin" {
		reason := MacOSUnavailableReason
		return &reason
	}
	if s.goos != "windows" && s.goos != "linux" {
		reason := msg.T("The current operating system does not support disk mounting")
		return &reason
	}
	return nil
}

func (s *Service) Create(ctx context.Context, args CreateArgs) (Entry, error) {
	if s.multiUser || ipc.OwnerID(ctx) != "" {
		return Entry{}, ipc.NewError(ipc.CodeUnsupported, MultiUserUnavailableReason)
	}
	if err := validateCreate(s.goos, args); err != nil {
		return Entry{}, ipc.BadParam(err)
	}
	hostID, err := s.authorizeSession(ctx, args.SessionID)
	if err != nil {
		return Entry{}, err
	}
	start := time.Now()
	key := s.mountKey(args.LocalPoint)
	if err := s.reserve(ctx, key); err != nil {
		return Entry{}, err
	}
	s.mu.Lock()
	if _, exists := s.owned[key]; exists {
		s.releaseLocked(key)
		s.mu.Unlock()
		return Entry{}, ipc.NewError(ipc.CodeBadParam, msg.T("This mount point already has a mount managed by this app. Unmount the existing one first."))
	}
	s.mu.Unlock()
	entry, err := s.create(ctx, args)
	s.mu.Lock()
	s.releaseLocked(key)
	if err == nil {
		entry.Managed = true
		s.recordLocked(key, ownedMount{entry: entry, hostID: hostID})
	}
	s.mu.Unlock()
	s.audit(ctx, args.SessionID, "create", args.RemotePath, args.LocalPoint, start, err)
	return entry, err
}

func (s *Service) create(ctx context.Context, args CreateArgs) (Entry, error) {
	if reason := s.Capability(); reason != nil {
		return Entry{}, ipc.NewError(ipc.CodeUnsupported, *reason)
	}
	entry := Entry{
		ID:         s.newID(),
		LocalPoint: args.LocalPoint,
		Remote:     args.RemotePath,
		SessionID:  stringPointer(args.SessionID),
	}
	createdAt := s.now().UnixMilli()
	entry.CreatedAt = &createdAt

	var input command
	var err error
	switch s.goos {
	case "windows":
		var executable string
		executable, err = s.lookPath("net", msg.T("Windows net command not found"))
		if err != nil {
			return Entry{}, err
		}
		input = command{name: executable, args: []string{"use", args.LocalPoint, args.RemotePath}}
		if args.Username != "" {
			input.args = append(input.args, "*", "/user:"+args.Username)
			input.stdin = []byte(args.Password + "\r\n")
			input.interactive = true
		}
		input.args = append(input.args, "/persistent:yes")
	case "linux":
		var executable string
		executable, err = s.lookPath("sshfs", msg.T("sshfs not found. Install it first (Debian/Ubuntu: apt install sshfs)."))
		if err != nil {
			return Entry{}, err
		}
		remote := args.RemotePath
		if args.Username != "" {
			remote = args.Username + "@" + remote
		}
		entry.Remote = remote
		input = command{
			name: executable,
			args: []string{remote, args.LocalPoint, "-o", "reconnect", "-o", "ServerAliveInterval=30"},
		}
		if args.Password != "" {
			input.args = append(input.args, "-o", "password_stdin")
			input.stdin = []byte(args.Password + "\n")
		}
	}
	if _, err := s.run(ctx, input, msg.T("Mount disk"), args.Password); err != nil {
		return Entry{}, err
	}
	return entry, nil
}

func (s *Service) Remove(ctx context.Context, args RemoveArgs) error {
	if s.multiUser || ipc.OwnerID(ctx) != "" {
		return ipc.NewError(ipc.CodeUnsupported, MultiUserUnavailableReason)
	}
	if err := validateRemove(s.goos, args); err != nil {
		return ipc.BadParam(err)
	}
	hostID, err := s.authorizeSession(ctx, args.SessionID)
	if err != nil {
		return err
	}
	start := time.Now()
	if reason := s.Capability(); reason != nil {
		err := ipc.NewError(ipc.CodeUnsupported, *reason)
		s.audit(ctx, args.SessionID, "remove", "", args.LocalPoint, start, err)
		return err
	}
	key := s.mountKey(args.LocalPoint)
	if err := s.reserve(ctx, key); err != nil {
		return err
	}
	s.mu.Lock()
	owned, exists := s.owned[key]
	if !exists {
		s.releaseLocked(key)
		s.mu.Unlock()
		return ipc.NewError(ipc.CodeNotFound, msg.T("Unable to confirm the mount ownership. After the app restarts, unmount it with system tools."))
	}
	if owned.entry.SessionID == nil || *owned.entry.SessionID != args.SessionID || owned.hostID != hostID {
		s.releaseLocked(key)
		s.mu.Unlock()
		return ipc.NewError(ipc.CodeForbidden, msg.T("Only mounts created by the current session can be disconnected"))
	}
	s.mu.Unlock()
	// forget drops the entry this call checked unless a listing pruned it
	// meanwhile. The caller holds s.mu.
	forget := func() {
		if current, ok := s.owned[key]; ok && current.seq == owned.seq {
			delete(s.owned, key)
		}
	}
	if s.sessionHost != nil {
		entries, listErr := s.List(ctx, true)
		if listErr != nil {
			s.mu.Lock()
			s.releaseLocked(key)
			s.mu.Unlock()
			return listErr
		}
		if !s.mountPresent(entries, owned.entry) {
			s.mu.Lock()
			s.releaseLocked(key)
			forget()
			s.mu.Unlock()
			return ipc.NewError(ipc.CodeNotFound, msg.T("The original mount no longer exists or the mount point is occupied by another mount; no unmount was performed"))
		}
	}
	err = s.remove(ctx, args.LocalPoint)
	s.mu.Lock()
	s.releaseLocked(key)
	if err == nil {
		forget()
	}
	s.mu.Unlock()
	s.audit(ctx, args.SessionID, "remove", "", args.LocalPoint, start, err)
	return err
}

func (s *Service) authorizeSession(ctx context.Context, sessionID string) (string, error) {
	if s.sessionHost == nil {
		return "", nil
	}
	if sessionID == "" {
		return "", ipc.NewError(ipc.CodeBadParam, msg.T("Missing session ID"))
	}
	hostID, err := s.sessionHost(ctx, sessionID)
	if err == nil {
		return hostID, nil
	}
	code := ipc.CodeInternal
	switch {
	case errors.Is(err, session.ErrForbidden):
		code = ipc.CodeForbidden
	case errors.Is(err, session.ErrSessionNotFound):
		code = ipc.CodeNotFound
	}
	return "", ipc.WrapError(code, msg.T("Unable to access the current session"), err)
}

func (s *Service) mountKey(point string) string {
	if s.goos == "windows" {
		return strings.ToLower(point)
	}
	return point
}

func (s *Service) mountPresent(entries []Entry, owned Entry) bool {
	for _, entry := range entries {
		if s.mountKey(entry.LocalPoint) != s.mountKey(owned.LocalPoint) {
			continue
		}
		if s.goos == "windows" {
			return strings.EqualFold(entry.Remote, owned.Remote)
		}
		return entry.Remote == owned.Remote
	}
	return false
}

func (s *Service) ListFor(ctx context.Context, args listRequest) ([]Entry, error) {
	if s.multiUser || ipc.OwnerID(ctx) != "" {
		return nil, ipc.NewError(ipc.CodeUnsupported, MultiUserUnavailableReason)
	}
	if args.SessionID == "" {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("Specify the current session"))
	}
	hostID, err := s.authorizeSession(ctx, args.SessionID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	listedAt := s.seq
	s.mu.Unlock()
	entries, err := s.List(ctx, args.ForceRefresh)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for point, owned := range s.owned {
		if owned.seq <= listedAt && !s.mountPresent(entries, owned.entry) {
			delete(s.owned, point)
		}
	}
	filtered := make([]Entry, 0)
	for _, entry := range entries {
		owned, ok := s.owned[s.mountKey(entry.LocalPoint)]
		if !ok || !s.mountPresent([]Entry{entry}, owned.entry) {
			continue
		}
		if owned.entry.SessionID == nil || *owned.entry.SessionID != args.SessionID || owned.hostID != hostID {
			continue
		}
		filtered = append(filtered, owned.entry)
	}
	return filtered, nil
}

func (s *Service) remove(ctx context.Context, localPoint string) error {
	if reason := s.Capability(); reason != nil {
		return ipc.NewError(ipc.CodeUnsupported, *reason)
	}
	var input command
	switch s.goos {
	case "windows":
		executable, err := s.lookPath("net", msg.T("Windows net command not found"))
		if err != nil {
			return err
		}
		input = command{name: executable, args: []string{"use", localPoint, "/delete", "/y"}}
	case "linux":
		executable, err := s.runner.LookPath("fusermount3")
		if err != nil {
			executable, err = s.runner.LookPath("fusermount")
		}
		if err != nil {
			return ipc.WrapError(ipc.CodeUnsupported, msg.T("fusermount3 or fusermount not found. Install the FUSE tools first."), err)
		}
		input = command{name: executable, args: []string{"-u", localPoint}}
	}
	_, err := s.run(ctx, input, msg.T("Unmount disk"), "")
	return err
}

func (s *Service) List(ctx context.Context, _ bool) ([]Entry, error) {
	var input command
	switch s.goos {
	case "windows":
		executable, err := s.lookPath("net", msg.T("Windows net command not found"))
		if err != nil {
			return nil, err
		}
		input = command{name: executable, args: []string{"use"}}
	case "darwin", "linux":
		executable, err := s.lookPath("mount", msg.T("mount command not found; unable to read the system mount table"))
		if err != nil {
			return nil, err
		}
		input = command{name: executable}
	default:
		return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("The current operating system does not support parsing the mount table"))
	}
	result, err := s.run(ctx, input, msg.T("Read the system mount table"), "")
	if err != nil {
		return nil, err
	}
	entries := ParseTable(s.goos, result.stdout)
	if entries == nil {
		entries = []Entry{}
	}
	return entries, nil
}

func (s *Service) lookPath(tool, message string) (string, error) {
	executable, err := s.runner.LookPath(tool)
	if err != nil {
		return "", ipc.WrapError(ipc.CodeUnsupported, message, err)
	}
	return executable, nil
}

func (s *Service) run(ctx context.Context, input command, action, secret string) (commandResult, error) {
	result, err := s.runner.Run(ctx, input)
	result.stdout = redact(result.stdout, secret)
	result.stderr = redact(result.stderr, secret)
	if err == nil {
		return result, nil
	}
	code := ipc.CodeInternal
	var exitErr *exec.ExitError
	var commandExitErr *commandExitError
	if !errors.As(err, &exitErr) && !errors.As(err, &commandExitErr) {
		code = ipc.CodeIO
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		code = ipc.CodeTimeout
	} else if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		code = ipc.CodeIO
	}
	detail := strings.TrimSpace(result.stderr)
	if stdout := strings.TrimSpace(result.stdout); stdout != "" {
		if detail != "" {
			detail += "\n"
		}
		detail += stdout
	}
	if detail == "" {
		detail = redact(err.Error(), secret)
	}
	return result, ipc.WrapError(code, msg.Sprintf("%s failed: %s", action, detail), err)
}

type auditPayload struct {
	Remote string `json:"remote,omitempty"`
	Point  string `json:"point"`
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
}

func (s *Service) audit(ctx context.Context, sessionID, operation, remote, point string, start time.Time, operationErr error) {
	if s.auditor == nil {
		return
	}
	exitCode := int32(0)
	payload := auditPayload{Remote: remote, Point: point, OK: operationErr == nil}
	if operationErr != nil {
		exitCode = 1
		payload.Error = operationErr.Error()
	}
	duration := time.Since(start).Milliseconds()
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := s.auditor.AuditInsert(auditCtx, store.AuditInput{
		SessionID:  stringPointer(sessionID),
		Source:     "user",
		Kind:       "mount",
		Payload:    payload,
		ExitCode:   &exitCode,
		DurationMS: &duration,
	})
	if err != nil && s.onError != nil {
		s.onError(msg.Errorf("Failed to write the mount audit: %w", err))
	}
}

func validateCreate(platform string, args CreateArgs) error {
	if strings.TrimSpace(args.RemotePath) == "" {
		return msg.New("The remote path cannot be empty")
	}
	if strings.TrimSpace(args.LocalPoint) == "" {
		return msg.New("The mount point cannot be empty")
	}
	if strings.ContainsRune(args.RemotePath, 0) || strings.ContainsRune(args.LocalPoint, 0) {
		return msg.New("A mount path cannot contain NUL characters")
	}
	if strings.ContainsAny(args.Password, "\r\n\x00") {
		return msg.New("The password cannot contain newlines or NUL characters")
	}
	if strings.ContainsAny(args.Username, "\r\n\x00") {
		return msg.New("The username cannot contain line breaks or NUL characters")
	}
	switch platform {
	case "windows":
		if args.Password != "" && args.Username == "" {
			return msg.New("A Windows mount that uses a password must also provide a username")
		}
		if windowsOption(args.RemotePath) || windowsOption(args.LocalPoint) {
			return msg.New("A Windows mount path cannot start with an option prefix")
		}
		if !validWindowsDrive(args.LocalPoint) {
			return msg.New("A Windows mount point must specify a drive letter (such as Z:); wildcards are not allowed")
		}
	case "linux":
		if strings.HasPrefix(args.RemotePath, "-") || strings.HasPrefix(args.LocalPoint, "-") {
			return msg.New("An SSHFS path cannot start with an option prefix")
		}
		colon := sshRemoteColon(args.RemotePath)
		if colon <= 0 {
			return msg.New("The SSHFS remote must be [user@]host:/path")
		}
		if strings.Contains(args.RemotePath[:colon], "@") {
			if args.Username != "" {
				return msg.New("The remote path already contains the username. Do not enter the username again.")
			}
		} else if args.Username != "" {
			if err := validateSSHUsername(args.Username); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateRemove(platform string, args RemoveArgs) error {
	if strings.TrimSpace(args.LocalPoint) == "" {
		return msg.New("The mount point cannot be empty")
	}
	if strings.ContainsRune(args.LocalPoint, 0) {
		return msg.New("A mount path cannot contain NUL characters")
	}
	if platform == "windows" && windowsOption(args.LocalPoint) || platform == "linux" && strings.HasPrefix(args.LocalPoint, "-") {
		return msg.New("An unmount path cannot start with an option prefix")
	}
	if platform == "windows" && !validWindowsDrive(args.LocalPoint) {
		return msg.New("A Windows unmount point must specify a drive letter (such as Z:); wildcards are not allowed")
	}
	return nil
}

func windowsOption(value string) bool {
	return strings.HasPrefix(value, "/") || strings.HasPrefix(value, "-")
}

func validateSSHUsername(username string) error {
	if username == "" || strings.ContainsAny(username, "@/") || strings.IndexFunc(username, unicode.IsSpace) >= 0 {
		return msg.New("The SSHFS username is invalid")
	}
	return nil
}

func sshRemoteColon(remote string) int {
	start := 0
	if strings.HasPrefix(remote, "[") {
		closing := strings.Index(remote, "]")
		if closing < 0 {
			return -1
		}
		start = closing + 1
	}
	colon := strings.Index(remote[start:], ":")
	if colon < 0 {
		return -1
	}
	return start + colon
}

func redact(value, secret string) string {
	if secret == "" {
		return value
	}
	return strings.ReplaceAll(value, secret, "[REDACTED]")
}

func stringPointer(value string) *string {
	if value == "" {
		return nil
	}
	copy := value
	return &copy
}
