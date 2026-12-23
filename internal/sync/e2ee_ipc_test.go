package sync

import (
	"context"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

func TestE2EECommandsAreClosedOnTheServer(t *testing.T) {
	instance := newTestInstance(t, true, WithMetadata("test", false))
	dispatcher := ipc.NewDispatcher()
	if err := instance.service.RegisterCommands(dispatcher); err != nil {
		t.Fatal(err)
	}
	commands := 0
	for _, command := range dispatcher.Commands() {
		if !strings.HasPrefix(command, "sync_e2ee_") {
			continue
		}
		commands++
		response := dispatcher.Dispatch(context.Background(), ipc.Request{Command: command, Args: []byte(`{"args":{}}`)}, ipc.Environment{})
		if response.OK || response.Error == nil || response.Error.Code != ipc.CodeUnsupported {
			t.Errorf("%s on the server = %+v", command, response)
		}
	}
	if commands != 30 {
		t.Fatalf("%d commands, want 30", commands)
	}
}
