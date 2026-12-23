package ipc

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"sort"
	"sync"
)

// syncStatusCommands change the sync status itself. Writes to synced data are noticed where they reach the database
// (internal/sync/local_changes.go), whichever command or background task makes them.
var syncStatusCommands = map[string]bool{
	"sync_link_set": true, "sync_kind_opt_in_set": true, "sync_import": true, "sync_repair_undecryptable": true,
}

type Environment struct {
	ClientID string
	Events   Emitter
	Streams  StreamFactory
}

type Call struct {
	Command  string
	Args     json.RawMessage
	Channel  ChannelRef
	ClientID string
	Events   Emitter
	Streams  StreamFactory
}

type Handler func(context.Context, *Call) (any, error)

type Dispatcher struct {
	mu       sync.RWMutex
	handlers map[string]Handler
}

func NewDispatcher() *Dispatcher {
	return &Dispatcher{handlers: make(map[string]Handler)}
}

func (d *Dispatcher) RegisterRaw(name string, handler Handler) error {
	if name == "" {
		return fmt.Errorf("command name is empty")
	}
	if handler == nil {
		return fmt.Errorf("command %s has no handler", name)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if _, exists := d.handlers[name]; exists {
		return fmt.Errorf("command %s is already registered", name)
	}
	d.handlers[name] = handler
	return nil
}

func (d *Dispatcher) Len() int {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return len(d.handlers)
}

func (d *Dispatcher) Commands() []string {
	d.mu.RLock()
	commands := make([]string, 0, len(d.handlers))
	for name := range d.handlers {
		commands = append(commands, name)
	}
	d.mu.RUnlock()
	sort.Strings(commands)
	return commands
}

func (d *Dispatcher) Dispatch(ctx context.Context, request Request, environment Environment) (response Response) {
	// Keep a non-logging sentinel until the handler has a chance to return. The
	// default response is replaced on every normal path; normalizing it here
	// would log an error for every successful IPC call.
	response = Failure(NewError(CodeInternal, "command dispatch did not run"))
	finished := func(Response) {}
	defer func() { finished(response) }()
	defer func() {
		if recovered := recover(); recovered != nil {
			response = Failure(WrapError(CodeInternal, msg.T("An internal error occurred while handling the request; try again"), fmt.Errorf("command %s panicked: %v", request.Command, recovered)))
		}
	}()

	d.mu.RLock()
	handler, ok := d.handlers[request.Command]
	d.mu.RUnlock()
	if !ok {
		return Failure(WrapError(CodeNotFound, msg.T("This version does not support this operation; refresh or update the app and try again"), fmt.Errorf("unknown command %q", request.Command)))
	}

	finished = observeCall(request.Command, len(request.Args))

	args := request.Args
	if len(args) == 0 {
		args = json.RawMessage("null")
	}
	call := &Call{
		Command:  request.Command,
		Args:     args,
		Channel:  request.Channel,
		ClientID: environment.ClientID,
		Events:   environment.Events,
		Streams:  environment.Streams,
	}
	if call.ClientID == "" {
		call.ClientID = request.ClientID
	}

	result, err := handler(ctx, call)
	if err != nil {
		return Failure(NormalizeError(err))
	}
	if syncStatusCommands[request.Command] {
		_ = Emit(ctx, call.Events, TopicSyncStatus, SyncStatusEvent{OwnerID: OwnerID(ctx)})
	}
	data, err := json.Marshal(result)
	if err != nil {
		return Failure(NormalizeError(fmt.Errorf("marshal command %s result: %w", request.Command, err)))
	}
	return Response{OK: true, Data: data}
}

func Failure(err *Error) Response {
	return Response{OK: false, Error: err}
}
