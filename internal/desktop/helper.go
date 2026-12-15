package desktop

import "github.com/n1ghtmare-dev/rhelper/internal/proto"

// HelperOptions configure RunHelper ("rh-agent desktop"); on Windows it also
// runs the tray icon.
type HelperOptions struct {
	// PipeName defaults to PipeName.
	PipeName string
	// OnState receives proto.EventState from the service (tray icon/menu).
	OnState func(proto.Event)
	// OnReady is called once the helper is connected and verified, before it
	// starts serving.
	OnReady func(h *Helper)
	// AgentLog is the service log the tray's «Открыть журнал» shows
	// (C:\ProgramData\RHelper\agent.log).
	AgentLog string
}
