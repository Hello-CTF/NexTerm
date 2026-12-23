package production

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/docker"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
)

type dockerLogsRequest struct {
	SessionID   string `json:"sessionId"`
	ContainerID string `json:"containerId"`
	Tail        int    `json:"tail"`
	Timestamps  bool   `json:"timestamps,omitempty"`
}

type dockerExecRequest struct {
	SessionID   string `json:"sessionId"`
	ContainerID string `json:"containerId"`
	Cmd         string `json:"cmd"`
	Cols        uint   `json:"cols"`
	Rows        uint   `json:"rows"`
	ClientID    string `json:"clientId"`
}

type dockerActionRequest struct {
	SessionID   string `json:"sessionId"`
	ContainerID string `json:"containerId"`
	Action      string `json:"action"`
	NewName     string `json:"newName"`
}

type dockerImageRequest struct {
	SessionID string `json:"sessionId"`
	Image     string `json:"image"`
	Force     bool   `json:"force"`
}

type dockerContainerRequest struct {
	SessionID   string `json:"sessionId"`
	ContainerID string `json:"containerId"`
	Path        string `json:"path"`
}

func (s *terminalCommandService) registerDocker(dispatcher *ipc.Dispatcher) error {
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, "docker_overview", func(ctx context.Context, _ *ipc.Call, input sessionIDRequest) (docker.Overview, error) {
				if _, err := s.authorizeDockerSession(ctx, input.SessionID); err != nil {
					return docker.Overview{}, terminalIPCError(err)
				}
				value, err := s.docker.Overview(ctx, input.SessionID)
				return value, terminalIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "docker_ps", func(ctx context.Context, _ *ipc.Call, input sessionIDRequest) ([]docker.ContainerSummary, error) {
				if _, err := s.authorizeDockerSession(ctx, input.SessionID); err != nil {
					return nil, terminalIPCError(err)
				}
				value, err := s.docker.PS(ctx, input.SessionID)
				return value, terminalIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "docker_logs_attach", func(ctx context.Context, call *ipc.Call, input dockerLogsRequest) (string, error) {
				if _, err := s.authorizeDockerSession(ctx, input.SessionID); err != nil {
					return "", terminalIPCError(err)
				}
				stream, sink, err := s.openDockerSink(ctx, call)
				if err != nil {
					return "", err
				}
				id, err := s.docker.AttachLogs(ctx, docker.LogsAttachRequest{
					SessionID: input.SessionID, Container: input.ContainerID, Tail: &input.Tail, Timestamps: input.Timestamps, Sink: sink,
				})
				if err != nil {
					_ = stream.Close()
					return "", terminalIPCError(err)
				}
				s.watchDockerStream(id, stream)
				s.endWithPage(id, stream)
				return id, nil
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, "docker_exec_attach", func(ctx context.Context, call *ipc.Call, input dockerExecRequest) (string, error) {
				if _, err := s.authorizeDockerSession(ctx, input.SessionID); err != nil {
					return "", terminalIPCError(err)
				}
				stream, sink, err := s.openDockerSink(ctx, call)
				if err != nil {
					return "", err
				}
				id, err := s.docker.AttachExec(ctx, docker.ExecAttachRequest{
					SessionID: input.SessionID, Container: input.ContainerID, CustomCmd: input.Cmd,
					Width: input.Cols, Height: input.Rows, Sink: sink,
				})
				if err != nil {
					_ = stream.Close()
					return "", terminalIPCError(err)
				}
				clientID := gridRequestClient(call.ClientID, input.ClientID)
				s.mu.Lock()
				s.dockerTabs[id] = &dockerTabInfo{
					sessionID: input.SessionID, cols: input.Cols, rows: input.Rows, sizeOwner: clientID,
					channels: map[string]string{call.Channel.ID: clientID},
				}
				s.mu.Unlock()
				s.watchDockerStream(id, stream)
				s.endWithPage(id, stream)
				return id, nil
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, "docker_action", func(ctx context.Context, _ *ipc.Call, input dockerActionRequest) (any, error) {
				connected, err := s.authorizeDockerSession(ctx, input.SessionID)
				if err != nil {
					return nil, terminalIPCError(err)
				}
				return nil, terminalIPCError(s.docker.Action(ctx, docker.ActionRequest{
					SessionID: input.SessionID, AssetID: connected.Asset().ID, Source: "user",
					Options: docker.ActionOptions{Container: input.ContainerID, Action: docker.Action(input.Action), NewName: input.NewName},
				}))
			})
		},
		func() error {
			return ipc.Register(dispatcher, "docker_images", func(ctx context.Context, _ *ipc.Call, input sessionIDRequest) ([]docker.ImageSummary, error) {
				if _, err := s.authorizeDockerSession(ctx, input.SessionID); err != nil {
					return nil, terminalIPCError(err)
				}
				value, err := s.docker.Images(ctx, input.SessionID)
				return value, terminalIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "docker_image_pull", func(ctx context.Context, _ *ipc.Call, input dockerImageRequest) (string, error) {
				if _, err := s.authorizeDockerSession(ctx, input.SessionID); err != nil {
					return "", terminalIPCError(err)
				}
				if strings.TrimSpace(input.Image) == "" {
					return "", ipc.BadParam(msg.Errorf("The image reference cannot be empty"))
				}
				value, err := s.docker.ImagePull(ctx, docker.ImagePullRequest{SessionID: input.SessionID, Reference: input.Image})
				return value, terminalIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "docker_image_remove", func(ctx context.Context, _ *ipc.Call, input dockerImageRequest) (any, error) {
				if _, err := s.authorizeDockerSession(ctx, input.SessionID); err != nil {
					return nil, terminalIPCError(err)
				}
				if strings.TrimSpace(input.Image) == "" {
					return nil, ipc.BadParam(msg.Errorf("The image reference cannot be empty"))
				}
				return nil, terminalIPCError(s.docker.ImageRemove(ctx, input.SessionID, input.Image, input.Force))
			})
		},
		func() error {
			return ipc.Register(dispatcher, "docker_inspect", func(ctx context.Context, _ *ipc.Call, input dockerContainerRequest) (json.RawMessage, error) {
				if _, err := s.authorizeDockerSession(ctx, input.SessionID); err != nil {
					return nil, terminalIPCError(err)
				}
				value, err := s.docker.Inspect(ctx, input.SessionID, input.ContainerID)
				return value, terminalIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "docker_stats", func(ctx context.Context, _ *ipc.Call, input sessionIDRequest) (string, error) {
				if _, err := s.authorizeDockerSession(ctx, input.SessionID); err != nil {
					return "", terminalIPCError(err)
				}
				value, err := s.docker.Stats(ctx, input.SessionID)
				return value, terminalIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "docker_container_list_dir", func(ctx context.Context, _ *ipc.Call, input dockerContainerRequest) ([]string, error) {
				if _, err := s.authorizeDockerSession(ctx, input.SessionID); err != nil {
					return nil, terminalIPCError(err)
				}
				value, err := s.docker.ContainerListDir(ctx, input.SessionID, input.ContainerID, input.Path)
				return value, terminalIPCError(err)
			})
		},
		func() error { return s.registerDockerMaintenance(dispatcher) },
	}
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}

func (s *terminalCommandService) authorizeDockerSession(ctx context.Context, sessionID string) (*session.Session, error) {
	return s.sessions.SessionFor(productionSessionRequestContext(ctx), sessionID)
}

func (s *terminalCommandService) openDockerSink(ctx context.Context, call *ipc.Call) (ipc.BinaryStream, docker.FrameSink, error) {
	stream, err := call.Streams.OpenBinary(ctx, call.Channel)
	if err != nil {
		return nil, nil, terminalIPCError(err)
	}
	return stream, dockerExecSink{stream: stream}, nil
}

// streamReplayType marks the bytes that follow on a terminal channel as
// replayed output (src/ipc/events.ts StreamReplayControl).
const streamReplayType = "nexterm.stream-replay"

// dockerExecSink delivers exec output to a terminal channel. A resumed exec
// announces its detached backlog in-band so the view renders it without
// replying to queries or raising notifications.
type dockerExecSink struct {
	stream ipc.BinaryStream
}

func (s dockerExecSink) Send(ctx context.Context, frame []byte) error {
	return s.stream.SendBinary(ctx, frame)
}

// unattendedSink lets a redeploy finish when its page was replaced: failing the send would abort it half way.
type unattendedSink struct{ docker.FrameSink }

func (s unattendedSink) Send(ctx context.Context, frame []byte) error {
	if err := s.FrameSink.Send(ctx, frame); err != nil && !errors.Is(err, ipc.ErrPageReplaced) {
		return err
	}
	return nil
}

func (s dockerExecSink) AnnounceReplay(ctx context.Context, bytes int) error {
	frame, err := json.Marshal(struct {
		Type  string `json:"type"`
		Bytes int    `json:"bytes"`
	}{Type: streamReplayType, Bytes: bytes})
	if err != nil {
		return err
	}
	stream, ok := s.stream.(ipc.JSONStream)
	if wrapped, isWrapper := s.stream.(interface{ jsonStream() (ipc.JSONStream, bool) }); !ok && isWrapper {
		stream, ok = wrapped.jsonStream()
	}
	if !ok {
		// Without an in-band control path the backlog is delivered
		// unmarked, as before.
		return nil
	}
	return stream.SendJSON(ctx, frame)
}

// endWithPage ends a log stream when its page is replaced and detaches an exec, which goes on and buffers its output
// until the new page resumes it.
func (s *terminalCommandService) endWithPage(id string, stream ipc.BinaryStream) {
	ipc.OnPageReplaced(stream, func() {
		s.mu.Lock()
		current := s.sinks[id] == stream
		s.mu.Unlock()
		if current {
			_ = s.docker.DetachStream(id)
		}
	})
}

func (s *terminalCommandService) watchDockerStream(id string, stream ipc.BinaryStream) {
	s.mu.Lock()
	if previous := s.sinks[id]; previous != nil && previous != stream {
		_ = previous.Close()
	}
	s.sinks[id] = stream
	s.mu.Unlock()
	release := func() {
		_ = stream.Close()
		s.mu.Lock()
		if s.sinks[id] == stream {
			delete(s.sinks, id)
		}
		s.mu.Unlock()
	}
	done, err := s.docker.StreamDone(id)
	if err != nil {
		// The stream already finished and left the registry; release the sink now.
		release()
		return
	}
	go func() {
		<-done
		release()
	}()
}

func (s *terminalCommandService) attachDocker(ctx context.Context, call *ipc.Call, id string) (attachedTabDTO, error) {
	stream, sink, err := s.openDockerSink(ctx, call)
	if err != nil {
		return attachedTabDTO{}, err
	}
	if err := s.docker.ResumeExec(id, sink); err != nil {
		_ = stream.Close()
		return attachedTabDTO{}, terminalIPCError(err)
	}
	s.watchDockerStream(id, stream)
	s.endWithPage(id, stream)
	sessionID, err := s.docker.StreamSession(id)
	if err != nil {
		return attachedTabDTO{}, terminalIPCError(err)
	}
	s.mu.Lock()
	meta := s.dockerTabs[id]
	if meta == nil {
		meta = &dockerTabInfo{sessionID: sessionID, cols: 80, rows: 24, sizeOwner: call.ClientID, channels: make(map[string]string)}
		s.dockerTabs[id] = meta
	}
	meta.channels = map[string]string{call.Channel.ID: call.ClientID}
	info := attachedTabDTO{
		TabID: id, SessionID: meta.sessionID, Cols: uint32(meta.cols), Rows: uint32(meta.rows),
		SizeOwner: nullableProductionString(meta.sizeOwner), Subscribers: 1, Viewers: 1,
		Shell: string(session.ShellUnknown),
	}
	s.mu.Unlock()
	if status, completed, err := s.docker.StreamStatus(id); err == nil {
		info.Exited = completed || status.Err != nil
	}
	return info, nil
}

func (s *terminalCommandService) detachDocker(id, _ string) error {
	s.mu.Lock()
	stream := s.sinks[id]
	delete(s.sinks, id)
	delete(s.dockerTabs, id)
	s.mu.Unlock()
	if stream != nil {
		_ = stream.Close()
	}
	return s.docker.DetachStream(id)
}

func (s *terminalCommandService) closeDocker(id string) error {
	s.mu.Lock()
	stream := s.sinks[id]
	delete(s.sinks, id)
	delete(s.dockerTabs, id)
	s.mu.Unlock()
	if stream != nil {
		_ = stream.Close()
	}
	return s.docker.CloseStream(id)
}

// writeDocker writes a client's input; the client becomes the size owner.
func (s *terminalCommandService) writeDocker(ctx context.Context, id, clientID string, data []byte) error {
	s.mu.Lock()
	if meta := s.dockerTabs[id]; meta != nil {
		meta.sizeOwner = clientID
	}
	s.mu.Unlock()
	return s.docker.WriteExec(ctx, id, data)
}

// resizeDocker applies the size owner's size; another client's size is
// ignored until its input makes it the owner. Unlike session tabs there is
// no handoff hold and no promotion: a docker exec stream has one attached
// channel at a time, so two clients never type into it together.
func (s *terminalCommandService) resizeDocker(ctx context.Context, id, clientID string, cols, rows uint) error {
	s.mu.Lock()
	owner := ""
	if meta := s.dockerTabs[id]; meta != nil {
		owner = meta.sizeOwner
	}
	s.mu.Unlock()
	if owner != "" && owner != clientID {
		return nil
	}
	return s.docker.ResizeExec(ctx, id, cols, rows)
}
