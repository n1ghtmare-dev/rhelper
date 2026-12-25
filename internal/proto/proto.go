// Package proto defines the wire protocol shared by rh-relay, rh-agent and rh-mcp.
//
// Every message is a single JSON object. Message kinds:
//   - Hello    — first message from the agent after connecting (has "device_id").
//   - Request  — sent to the agent (has "id" and "op").
//   - Response — sent by the agent in reply to a Request (has "id" and "ok").
//   - Event    — out-of-band notification in either direction (has non-empty "event").
//
// Discriminator: a message with a non-empty top-level "event" field is an Event
// (use IsEvent); anything else is a Request (towards the agent) or a
// Response/Hello (from the agent).
package proto

import "encoding/json"

// Operations.
const (
	OpPing       = "ping"
	OpSysInfo    = "sysinfo"
	OpExec       = "exec"
	OpFileRead   = "file_read"
	OpFileWrite  = "file_write"
	OpDownload   = "download"
	OpScreenshot = "screenshot"
	OpMouse      = "mouse"
	OpKeyboard   = "keyboard"
	OpUpdate     = "update"
)

// Error codes returned in Response.Error.
const (
	ErrOffline   = "device_offline"
	ErrPaused    = "device_paused"
	ErrNoDesktop = "no_interactive_session"
	ErrTimeout   = "timeout"
	ErrUnknownOp = "unknown_op"
	// ErrDisconnected: the device connection dropped while a call was pending.
	ErrDisconnected = "device_disconnected"
)

// Limits.
const (
	ExecDefaultTimeoutSec = 120
	ExecMaxTimeoutSec     = 3600
	FileReadMaxBytes      = 50 << 20 // 50 MiB: largest file rh_push_file/rh_pull_file move
	ScreenshotDefaultSide = 1600
	// FileChunkSize is the largest piece of a file one file_read/file_write
	// call carries: files move in chunks so no single WebSocket message is
	// bigger than ~3 MiB (base64 + JSON) and pings keep flowing in between.
	FileChunkSize = 2 << 20 // 2 MiB
	// UpdateCallTimeoutSec is the relay wait for OpUpdate: more than the
	// agent's own limits for it (manifest 30 s + download and self-test of the
	// new binary 10 min) plus a margin, so the caller sees the agent's real error
	// rather than a timeout.
	UpdateCallTimeoutSec = 11 * 60
)

// Request is a call to the agent.
type Request struct {
	ID   string          `json:"id"`
	Op   string          `json:"op"`
	Args json.RawMessage `json:"args,omitempty"`
}

// Response is the agent's reply to a Request with the same ID.
type Response struct {
	ID     string          `json:"id"`
	OK     bool            `json:"ok"`
	Error  string          `json:"error,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
}

// Hello is the first message the agent sends after connecting.
type Hello struct {
	DeviceID string `json:"device_id"`
	Version  string `json:"version"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Hostname string `json:"hostname"`
	Desktop  bool   `json:"desktop"`
}

// Event names (direction; fields used).
const (
	EventPaused    = "paused"    // agent → relay, desktop helper → service; Value: paused on/off; Until (helper only): deadline, 0 = until restart
	EventRenamed   = "renamed"   // relay → agent; Name: new device name
	EventState     = "state"     // service → desktop helper; Online, Paused, Busy, Name
	EventExit      = "exit"      // desktop helper → service; no fields
	EventUninstall = "uninstall" // desktop helper → service; no fields
)

// Event is an out-of-band notification (not a reply to a Request).
type Event struct {
	Event  string `json:"event"`
	Value  *bool  `json:"value,omitempty"`
	Name   string `json:"name,omitempty"`
	Online bool   `json:"online,omitempty"`
	Paused bool   `json:"paused,omitempty"`
	Busy   bool   `json:"busy,omitempty"`
	// Until is the pause deadline (Unix seconds) the tray asks for; 0 with
	// Value=true means «до перезагрузки» (until the service restarts).
	Until int64 `json:"until,omitempty"`
}

// IsEvent reports whether data is a JSON object with a non-empty top-level
// "event" field. Invalid JSON and non-objects are not events.
func IsEvent(data []byte) bool {
	var probe struct {
		Event string `json:"event"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return false
	}
	return probe.Event != ""
}

// SysInfo is the result of OpSysInfo.
type SysInfo struct {
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Hostname string `json:"hostname"`
	Version  string `json:"version"`
	Uptime   string `json:"uptime"`
	User     string `json:"user"`
	Desktop  bool   `json:"desktop"`
}

// ExecArgs are the arguments of OpExec.
type ExecArgs struct {
	Shell      string `json:"shell"` // powershell|cmd|bash|sh
	Command    string `json:"command"`
	Cwd        string `json:"cwd"`
	TimeoutSec int    `json:"timeout_sec"` // 0 → 120, max 3600
}

// Normalized returns a copy with TimeoutSec defaulted (<=0 → 120) and capped (3600).
func (a ExecArgs) Normalized() ExecArgs {
	if a.TimeoutSec <= 0 {
		a.TimeoutSec = ExecDefaultTimeoutSec
	}
	if a.TimeoutSec > ExecMaxTimeoutSec {
		a.TimeoutSec = ExecMaxTimeoutSec
	}
	return a
}

// ExecResult is the result of OpExec.
type ExecResult struct {
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	TimedOut   bool   `json:"timed_out"`
	Truncated  bool   `json:"truncated"`
	DurationMs int64  `json:"duration_ms"`
}

// FileReadArgs are the arguments of OpFileRead: one chunk of the file
// (files larger than FileReadMaxBytes are refused).
type FileReadArgs struct {
	Path   string `json:"path"`
	Offset int64  `json:"offset,omitempty"`
	Length int64  `json:"length,omitempty"` // 0 or more than FileChunkSize → FileChunkSize
}

// FileReadResult is the result of OpFileRead: the chunk at Offset, the
// total file Size, and EOF when the chunk reaches the end of the file.
type FileReadResult struct {
	DataB64 string `json:"data_b64"`
	Offset  int64  `json:"offset"`
	Size    int64  `json:"size"`
	EOF     bool   `json:"eof"`
}

// FileWriteArgs are the arguments of OpFileWrite: one chunk (at most
// FileChunkSize bytes) of a file being uploaded.
//
// The chunks go to a temp file next to Path that replaces Path atomically
// (rename) on the Final chunk, so Path is never seen half-written:
//   - the first chunk has Offset 0 and Truncate: a new temp file is created
//     and its name comes back in FileWriteResult.Upload (unless it is also
//     Final);
//   - every next chunk passes that Upload and the Offset of its first byte,
//     which must equal the bytes received so far (chunks go in order);
//   - Abort (with Upload) deletes the temp file of an upload given up.
//
// Any failed chunk deletes the temp file: the upload must start over.
type FileWriteArgs struct {
	Path     string `json:"path"`
	DataB64  string `json:"data_b64"`
	Mkdirs   bool   `json:"mkdirs"`
	Offset   int64  `json:"offset,omitempty"`
	Truncate bool   `json:"truncate,omitempty"`
	Final    bool   `json:"final,omitempty"`
	Upload   string `json:"upload,omitempty"`
	Abort    bool   `json:"abort,omitempty"`
}

// FileWriteResult is the result of OpFileWrite: bytes received so far (the
// file size after the Final chunk) and, until then, the upload's temp name.
type FileWriteResult struct {
	Size   int64  `json:"size"`
	Upload string `json:"upload,omitempty"`
}

// DownloadArgs are the arguments of OpDownload (the device fetches URL itself).
type DownloadArgs struct {
	URL  string `json:"url"`
	Path string `json:"path"`
}

// DownloadResult is the result of OpDownload.
type DownloadResult struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// ScreenshotArgs are the arguments of OpScreenshot.
type ScreenshotArgs struct {
	Display int `json:"display"`  // -1 = all displays
	MaxSide int `json:"max_side"` // 0 → 1600
	// Format "jpeg" asks for a JPEG (several times smaller, faster to encode);
	// agents older than OpAct ignore it and answer with a PNG.
	Format string `json:"format,omitempty"`
}

// Normalized returns a copy with MaxSide defaulted (<=0 → ScreenshotDefaultSide).
func (a ScreenshotArgs) Normalized() ScreenshotArgs {
	if a.MaxSide <= 0 {
		a.MaxSide = ScreenshotDefaultSide
	}
	return a
}

// Screenshot is the result of OpScreenshot.
type Screenshot struct {
	PNGB64  string  `json:"png_b64"`        // the picture, whatever Mime says
	Mime    string  `json:"mime,omitempty"` // "" = image/png
	Width   int     `json:"width"`
	Height  int     `json:"height"`
	Scale   float64 `json:"scale"`
	OriginX int     `json:"origin_x"`
	OriginY int     `json:"origin_y"`
}

// MouseArgs are the arguments of OpMouse. X, Y are in pixels of the last screenshot.
type MouseArgs struct {
	Action string `json:"action"` // move|click|double|right|middle|down|up|scroll
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Dy     int    `json:"dy"`
}

// KeyboardArgs are the arguments of OpKeyboard.
type KeyboardArgs struct {
	Text string `json:"text"`
	Keys string `json:"keys"` // e.g. "ctrl+shift+esc", "enter", "win+r"
}

// UpdateResult is the result of OpUpdate.
type UpdateResult struct {
	From string `json:"from"`
	To   string `json:"to"`
}
